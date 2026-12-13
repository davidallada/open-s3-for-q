// Package compat runs S3 client tests against the real open-s3-for-q binary.
// TestMain builds the binary and starts it over a temp directory with a
// throwaway TLS certificate; every test talks to it over HTTPS, because AWS
// SDKs only send streamed trailer checksums over TLS.
//
// With OS3Q_COMPAT_ENDPOINT set (for example https://nas:7070) nothing is built
// or started: the tests run against that server, with the access key in
// OS3Q_COMPAT_ACCESS_KEY and OS3Q_COMPAT_SECRET_KEY, in a bucket named "compat"
// that must exist. They leave their objects in it. OS3Q_COMPAT_CA_FILE names a
// PEM certificate to trust instead of the system's, such as the NAS's self-signed one.
package compat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/davidallada/open-s3-for-q/internal/testcert"
	"github.com/davidallada/open-s3-for-q/internal/testport"
)

const (
	accessKey = "compataccess"
	secretKey = "compatsecret"
	bucket    = "compat"
	mib       = 1 << 20
)

// client is shared by all tests. lastRequest holds the headers of the most
// recent request it sent; it is atomic because multipart helpers send in parallel.
var (
	client      *s3.Client
	endpoint    = os.Getenv("OS3Q_COMPAT_ENDPOINT")
	lastRequest atomic.Pointer[http.Header]
)

type recordingTransport struct{ next http.RoundTripper }

func (r recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h := req.Header.Clone()
	lastRequest.Store(&h)
	return r.next.RoundTrip(req)
}

// errPortTaken: the gateway found its free port taken by another process before it bound it.
var errPortTaken = errors.New("port taken before the gateway bound it")

func TestMain(m *testing.M) {
	code, err := runSuite(m)
	for try := 2; errors.Is(err, errPortTaken) && try <= 5; try++ {
		fmt.Fprintln(os.Stderr, "compat: starting the gateway again on another port:", err)
		endpoint = "" // runSuite set it to the gateway it started
		code, err = runSuite(m)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "compat:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func runSuite(m *testing.M) (int, error) {
	access, secret := os.Getenv("OS3Q_COMPAT_ACCESS_KEY"), os.Getenv("OS3Q_COMPAT_SECRET_KEY")
	var transport http.RoundTripper = http.DefaultTransport
	var exited chan error // stays nil, and so never ready, for a server we did not start
	var stderr bytes.Buffer
	if endpoint == "" {
		tmp, err := os.MkdirTemp("", "os3q-compat-")
		if err != nil {
			return 0, err
		}
		defer os.RemoveAll(tmp)

		bin := filepath.Join(tmp, "open-s3-for-q")
		build := exec.Command("go", "build", "-o", bin, "../../cmd/open-s3-for-q")
		if out, err := build.CombinedOutput(); err != nil {
			return 0, fmt.Errorf("build: %w\n%s", err, out)
		}
		certFile, keyFile, pool, err := testcert.Write(tmp)
		if err != nil {
			return 0, err
		}
		addr, err := testport.Addr()
		if err != nil {
			return 0, err
		}
		// One registered bucket in one share; the tests use the administrator's key.
		share := filepath.Join(tmp, "share")
		if err := os.MkdirAll(filepath.Join(share, bucket), 0o755); err != nil {
			return 0, err
		}
		state := fmt.Sprintf(`{"spaces":[{"name":"s","path":%q}],"buckets":[{"name":%q,"space":"s","dir":%q}]}`, share, bucket, bucket)
		if err := os.WriteFile(filepath.Join(tmp, "registry.json"), []byte(state), 0o600); err != nil {
			return 0, err
		}

		gw := exec.Command(bin, "-state-dir", tmp, "-listen", addr, "-tls-cert", certFile, "-tls-key", keyFile)
		gw.Env = append(os.Environ(), "OS3Q_ROOT_ACCESS_KEY="+accessKey, "OS3Q_ROOT_SECRET_KEY="+secretKey)
		gw.Stderr = io.MultiWriter(os.Stderr, &stderr)
		if err := gw.Start(); err != nil {
			return 0, err
		}
		exited = make(chan error, 1)
		go func() { exited <- gw.Wait() }()
		defer func() {
			gw.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(15 * time.Second):
				gw.Process.Kill()
			}
		}()

		endpoint, access, secret = "https://"+addr, accessKey, secretKey
		transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	} else if caFile := os.Getenv("OS3Q_COMPAT_CA_FILE"); caFile != "" {
		ca, err := os.ReadFile(caFile)
		if err != nil {
			return 0, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return 0, fmt.Errorf("OS3Q_COMPAT_CA_FILE %s holds no PEM certificate", caFile)
		}
		transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	}

	// LoadDefaultConfig, as applications do: it is what turns the SDK's default checksums on.
	ctx := context.Background()
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(access, secret, "")),
		config.WithHTTPClient(&http.Client{Transport: recordingTransport{transport}}),
	)
	if err != nil {
		return 0, err
	}
	client = s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})
	deadline := time.Now().Add(15 * time.Second)
	for {
		// Bounded: whatever took the port may accept and never answer.
		probe, cancelProbe := context.WithTimeout(ctx, 2*time.Second)
		_, err := client.HeadBucket(probe, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
		cancelProbe()
		if err == nil {
			break
		}
		select {
		case err := <-exited:
			// Wait has returned, so stderr holds all the gateway wrote.
			if strings.Contains(stderr.String(), "address already in use") {
				return 0, fmt.Errorf("gateway exited early: %v: %w", err, errPortTaken)
			}
			return 0, fmt.Errorf("gateway exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%s not ready: %w", endpoint, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return m.Run(), nil
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// assertObject fails the test unless the stored object has exactly the bytes in want.
func assertObject(t *testing.T, key string, want []byte) {
	t.Helper()
	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
	if err != nil {
		t.Fatalf("GetObject %s: %v", key, err)
	}
	defer out.Body.Close()
	h := sha256.New()
	n, err := io.Copy(h, out.Body) // the SDK validates the stored checksum while this reads
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if wantSum := sha256.Sum256(want); n != int64(len(want)) || [32]byte(h.Sum(nil)) != wantSum {
		t.Fatalf("%s: got %d bytes with SHA-256 %x, want %d bytes with %x", key, n, h.Sum(nil), len(want), wantSum)
	}
}
