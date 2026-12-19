package main

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/testcert"
)

// startTLSGateway runs the command with S3 over HTTPS on its address and over plain
// HTTP on a second one (-listen-http), and returns both.
func startTLSGateway(t *testing.T, s *site, flags ...string) (https, plain running) {
	t.Helper()
	certFile, keyFile, ca, err := testcert.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	https = launch(t, s.stateDir, s.nas, ca, append([]string{"-tls-cert", certFile, "-tls-key", keyFile, "-listen-http", freePort}, flags...)...)
	return https, running{addr: https.listen["-listen-http"]}
}

// An object written over plain HTTP reads back, the same bytes, over HTTPS: both ports serve one gateway.
func TestPlainPortServesWhatHTTPSServes(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1")
	https, plain := startTLSGateway(t, s)
	ctx, bucket, key, body := t.Context(), aws.String("bucket1"), aws.String("k"), []byte("sent in clear")

	if _, err := plain.client(rootAccess, rootSecret).PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: key, Body: bytes.NewReader(body)}); err != nil {
		t.Fatal(err)
	}
	if got := objectBody(t, https.client(rootAccess, rootSecret), *bucket, *key); !bytes.Equal(got, body) {
		t.Fatalf("GetObject over HTTPS = %q; want %q", got, body)
	}
}

// consoleURLs are the HTTPS and plain-HTTP S3 addresses the console gives: the NAS's address, each port.
func consoleURLs(https, plain running) (httpsURL, plainURL string) {
	_, port, _ := strings.Cut(https.addr, ":")
	_, plainPort, _ := strings.Cut(plain.addr, ":")
	return "https://" + lanAddr + ":" + port, "http://" + lanAddr + ":" + plainPort
}

// unsigned sends GET / without a signature and returns the status and the S3 error code.
func unsigned(t *testing.T, g running) (status int, code string) {
	t.Helper()
	resp, err := g.httpClient().Get(g.endpoint() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e struct{ Code string }
	if err := xml.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, e.Code
}

// The plain port refuses a request without a key just as the HTTPS port does.
func TestPlainPortRefusesUnsignedLikeHTTPS(t *testing.T) {
	https, plain := startTLSGateway(t, newSite(t))

	httpsStatus, httpsCode := unsigned(t, https)
	plainStatus, plainCode := unsigned(t, plain)
	if httpsStatus != http.StatusForbidden || plainStatus != httpsStatus || plainCode != httpsCode {
		t.Fatalf("unsigned GET /: plain HTTP = %d %s, HTTPS = %d %s; want both 403 with one code", plainStatus, plainCode, httpsStatus, httpsCode)
	}
}

// twoRequests sends GET / twice on a client of its own and returns whether the first answer said
// Connection: close (Go moves that header to resp.Close) and whether the second request went over
// the first one's connection.
func twoRequests(t *testing.T, g running) (closes, reused bool) {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: g.ca}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	for i := range 2 {
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(c httptrace.GotConnInfo) { reused = c.Reused }})
		req, err := http.NewRequestWithContext(ctx, "GET", g.endpoint()+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		// The body must be read to the end for the connection to go back to the pool.
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if i == 0 {
			closes = resp.Close
		}
	}
	return closes, reused
}

// Both S3 ports keep a connection open for the next request, so a client does not pay a new TCP
// and TLS handshake for each one.
func TestS3PortsKeepConnectionsAlive(t *testing.T) {
	https, plain := startTLSGateway(t, newSite(t))

	httpsCloses, httpsReused := twoRequests(t, https)
	plainCloses, plainReused := twoRequests(t, plain)
	if !httpsReused || !plainReused || httpsCloses || plainCloses {
		t.Fatalf("second request reused the connection: HTTPS %v, plain HTTP %v; Connection: close: HTTPS %v, plain HTTP %v; want reused and no close",
			httpsReused, plainReused, httpsCloses, plainCloses)
	}
}

// Overview shows the HTTPS endpoint and the plain-HTTP one, both at the NAS's address.
func TestConsoleShowsBothEndpoints(t *testing.T) {
	https, plain := startTLSGateway(t, newSite(t))
	httpsURL, plainURL := consoleURLs(https, plain)
	https.adminClient(t).page("/", httpsURL+"<", plainURL+"<")
}

// servedCertificate is the certificate the gateway's HTTPS port presents.
func servedCertificate(t *testing.T, g running) []byte {
	t.Helper()
	resp, err := g.httpClient().Get(g.endpoint() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.TLS.PeerCertificates[0].Raw
}

// Overview links the certificate the HTTPS port presents, as a file a client takes as its CA bundle.
func TestConsoleDownloadsTheCertificate(t *testing.T) {
	https, _ := startTLSGateway(t, newSite(t))
	browser := https.adminClient(t)
	browser.page("/", `href="`+admin.Path+`/certificate"`)

	resp, body := browser.send(browser.request("GET", "/certificate", nil))
	block, rest := pem.Decode([]byte(body))
	if resp.StatusCode != http.StatusOK || block == nil || !bytes.Equal(block.Bytes, servedCertificate(t, https)) || len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("GET /certificate = %d:\n%s\nwant 200 and the certificate the HTTPS port presents", resp.StatusCode, body)
	}
	if got, want := resp.Header.Get("Content-Disposition"), `attachment; filename="nas-s3.pem"`; got != want {
		t.Errorf("Content-Disposition = %q, want %q", got, want)
	}
}

// A certificate file that also holds the private key gives the certificate only.
func TestCertificateDownloadLeavesOutTheKey(t *testing.T) {
	s := newSite(t)
	dir := t.TempDir()
	certFile, keyFile, ca, err := testcert.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := os.ReadFile(certFile)
	key, _ := os.ReadFile(keyFile)
	both := filepath.Join(dir, "both.pem")
	if err := os.WriteFile(both, append(cert, key...), 0o600); err != nil {
		t.Fatal(err)
	}
	gw := launch(t, s.stateDir, s.nas, ca, "-tls-cert", both, "-tls-key", keyFile)

	if _, body := gw.adminClient(t).get("/certificate"); body != string(cert) {
		t.Fatalf("GET /certificate =\n%s\nwant the certificate alone:\n%s", body, cert)
	}
}

// The certificate is given only to a browser logged in to the NAS as an administrator.
func TestCertificateNeedsTheNASLogin(t *testing.T) {
	https, _ := startTLSGateway(t, newSite(t))
	stranger := https.adminClient(t)
	stranger.sid = ""

	if status, body := stranger.get("/certificate"); status != http.StatusUnauthorized || strings.Contains(body, "CERTIFICATE") {
		t.Fatalf("GET /certificate without a session = %d:\n%s\nwant 401 and no certificate", status, body)
	}
}

// S3 over plain HTTP alone has no certificate: no link, and nothing at its address.
func TestNoCertificateWithoutTLS(t *testing.T) {
	browser := newSite(t).start().adminClient(t)
	_, overview := browser.get("/")
	status, _ := browser.get("/certificate")
	if strings.Contains(overview, "/certificate") || status != http.StatusNotFound {
		t.Fatalf("without TLS: Overview links the certificate %v, GET /certificate = %d; want no link and 404", strings.Contains(overview, "/certificate"), status)
	}
}

// Requests on the plain port are counted with those on the HTTPS port.
func TestPlainPortRequestsAreCounted(t *testing.T) {
	s := newSite(t)
	s.addBucket(metricsBucket)
	https, plain := startTLSGateway(t, s, "-metrics-listen", freePort)
	ctx, bucket := t.Context(), aws.String(metricsBucket)

	for _, g := range []running{https, plain} {
		if _, err := g.client(rootAccess, rootSecret).PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("k"), Body: bytes.NewReader(make([]byte, objectSize))}); err != nil {
			t.Fatal(err)
		}
	}

	_, scrape := httpGet(t, https.listen["-metrics-listen"], "/metrics")
	wantLines(t, scrape, `os3q_s3_requests_total{code="200",kind="object",method="PUT"} 2`)
}

// With a plain-HTTP port, a new key's snippets point at it, so a client that connects by IP works as
// pasted; About lists both addresses and says which needs the certificate.
func TestSnippetsAndAboutGiveThePlainEndpoint(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	https, plain := startTLSGateway(t, s)
	httpsURL, plainURL := consoleURLs(https, plain)
	browser := https.adminClient(t)

	_, body, _ := browser.submit("/keys", url.Values{"key": {"alice"}})
	for _, want := range []string{"aws --endpoint-url " + plainURL + " s3 ls", "endpoint = " + plainURL + "\n", plainURL + " ", "AWS_ENDPOINT_URL=" + plainURL} {
		if !strings.Contains(body, want) {
			t.Errorf("new key: no %q", want)
		}
	}
	if strings.Contains(body, httpsURL) {
		t.Errorf("new key: a snippet gives %s, which needs the certificate", httpsURL)
	}
	browser.page("/about", plainURL+"<", httpsURL+"<", "needs this NAS's certificate", "Path style: <span class=\"mono\">"+plainURL+"/bucket/key")
}

// viaProxy sends a console request as the NAS's web server passes on one from a page on origin,
// opened at nas.example through an ingress that appends its own host to X-Forwarded-Host.
func (c adminClient) viaProxy(origin, method, path string, form url.Values) (int, string) {
	c.t.Helper()
	req := c.form(method, path, form)
	req.Host = "ingress.internal:8080"
	req.Header.Set("X-Forwarded-Host", "nas.example, ingress.internal:8080")
	req.Header.Set("Origin", origin)
	resp, body := c.send(req)
	return resp.StatusCode, body
}

// The console sends S3 clients to the NAS's own address, one URL per copy field, whatever host
// the browser used: a proxy in front of the console need not pass S3 on.
func TestConsoleAddressIgnoresTheBrowsersHost(t *testing.T) {
	s, _ := consoleSite(t)
	https, plain := startTLSGateway(t, s)
	httpsURL, plainURL := consoleURLs(https, plain)
	browser := https.adminClient(t)

	_, overview := browser.viaProxy("https://nas.example", "GET", "/", nil)
	_, newKey := browser.viaProxy("https://nas.example", "POST", "/keys", url.Values{"key": {"alice"}})

	if !strings.Contains(overview, `id="endpoint-http">`+plainURL+"<") || !strings.Contains(overview, `id="endpoint">`+httpsURL+"<") {
		t.Errorf("Overview does not give %s and %s, each alone in its copy field", plainURL, httpsURL)
	}
	if !strings.Contains(newKey, "AWS_ENDPOINT_URL="+plainURL+"\n") {
		t.Errorf("new key: no AWS_ENDPOINT_URL=%s on a line of its own", plainURL)
	}
	if strings.Contains(overview+newKey, "nas.example") || strings.Contains(overview+newKey, "ingress.internal") {
		t.Error("an S3 address is built from the browser's host")
	}
}

// Behind a chain of proxies X-Forwarded-Host is a list; the host the browser asked for is its
// first entry, so a form from that page passes and one from a proxy's host does not.
func TestConsoleTakesTheFirstForwardedHost(t *testing.T) {
	s, _ := consoleSite(t)
	browser := s.start().adminClient(t)

	ownPage, _ := browser.viaProxy("https://nas.example", "POST", "/keys", url.Values{"key": {"alice"}})
	proxyPage, _ := browser.viaProxy("https://ingress.internal:8080", "POST", "/keys", url.Values{"key": {"alice"}})

	if ownPage != http.StatusOK || proxyPage != http.StatusForbidden {
		t.Errorf("Create key from nas.example = %d, from ingress.internal:8080 = %d; want 200 and 403", ownPage, proxyPage)
	}
}

// Without the NAS's own address the console says so, and shows no S3 address that would not work.
func TestConsoleSaysWhenTheNASAddressIsNotFound(t *testing.T) {
	s, _ := consoleSite(t)
	s.nas.LAN = ""
	browser := s.start().adminClient(t)
	notFound := "The NAS's network address was not found"

	overview := browser.page("/", notFound)
	browser.page("/about", notFound)
	_, newKey, _ := browser.submit("/keys", url.Values{"key": {"alice"}})

	if !strings.Contains(newKey, notFound) || strings.Contains(newKey, "AWS_ENDPOINT_URL=") {
		t.Error("new key: the snippets are shown without an address, or the page does not say why")
	}
	if strings.Contains(overview, `id="endpoint"`) {
		t.Error("Overview shows an endpoint copy field without an address")
	}
}
