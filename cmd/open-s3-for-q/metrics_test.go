package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const metricsBucket, objectSize = "metricsbucket", 1000

// wantLines fails the test for each line that is not a whole line of the scrape.
func wantLines(t *testing.T, scrape string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+scrape, "\n"+line+"\n") {
			t.Errorf("no line %q in /metrics:\n%s", line, scrape)
		}
	}
}

// A PutObject of objectSize bytes, a GetObject of it and a HeadObject of a key
// that is not there, then what Prometheus would read from /metrics.
func TestMetricsAfterTraffic(t *testing.T) {
	s := newSite(t)
	s.addBucket(metricsBucket)
	gw := startGateway(t, s.stateDir, s.nas, "-metrics-listen", freePort)
	client := gw.client(rootAccess, rootSecret)
	ctx, bucket := t.Context(), aws.String(metricsBucket)

	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("k"), Body: bytes.NewReader(make([]byte, objectSize))}); err != nil {
		t.Fatal(err)
	}
	objectBody(t, client, metricsBucket, "k")
	if _, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: aws.String("missing")}); err == nil {
		t.Fatal("HeadObject of a missing key succeeded")
	}

	status, scrape := httpGet(t, gw.listen["-metrics-listen"], "/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200:\n%s", status, scrape)
	}
	wantLines(t, scrape,
		`os3q_s3_requests_total{code="200",kind="object",method="PUT"} 1`,
		`os3q_s3_requests_total{code="200",kind="object",method="GET"} 1`,
		`os3q_s3_requests_total{code="404",kind="object",method="HEAD"} 1`,
		`os3q_s3_request_body_bytes_total{kind="object",method="PUT"} 1000`,
		`os3q_s3_response_body_bytes_total{kind="object",method="GET"} 1000`,
		`os3q_s3_response_body_bytes_total{kind="object",method="HEAD"} 0`,
		`os3q_s3_request_duration_seconds_count{kind="object",method="PUT"} 1`,
		`os3q_s3_request_duration_seconds_count{kind="object",method="GET"} 1`,
	)
	// Bucket names and access keys come from unauthenticated requests too: as labels
	// they would make series without bound, and they are not the scraper's business.
	for _, secretish := range []string{metricsBucket, rootAccess} {
		if strings.Contains(scrape, secretish) {
			t.Errorf("/metrics contains %q", secretish)
		}
	}
}

// Without -metrics-listen no listener serves metrics, not the S3 one, not the admin one, and Overview names no metrics address.
func TestNoMetricsWithoutTheFlag(t *testing.T) {
	gw := newSite(t).start()
	for _, addr := range []string{gw.addr, gw.admin} {
		if status, body := httpGet(t, addr, "/metrics"); status == http.StatusOK || strings.Contains(body, "os3q_s3_") {
			t.Errorf("GET %s/metrics = %d with metrics, want none:\n%s", addr, status, body)
		}
	}
	if _, overview := gw.adminClient(t).get("/"); strings.Contains(overview, "/metrics") {
		t.Error("Overview names a metrics address with no -metrics-listen")
	}
}

// Overview gives the address Prometheus scrapes: at the host of -metrics-listen, or at the NAS's own
// address when the metrics are on every one.
func TestConsoleShowsTheMetricsAddress(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:0": "127.0.0.1:0",
		":0":          lanAddr + ":0",
		"0.0.0.0:0":   lanAddr + ":0",
		"[::]:0":      lanAddr + ":0",
	} {
		t.Run(listen, func(t *testing.T) {
			s := newSite(t)
			gw := startGateway(t, s.stateDir, s.nas, "-metrics-listen", listen)
			gw.adminClient(t).page("/", "http://"+want+"/metrics<")
		})
	}
}
