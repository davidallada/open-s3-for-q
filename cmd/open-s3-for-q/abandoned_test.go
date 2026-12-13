package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// openUploads lists the keys of the bucket's multipart uploads.
func openUploads(t *testing.T, client *s3.Client, bucket string) []string {
	t.Helper()
	out, err := client.ListMultipartUploads(t.Context(), &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket)})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, u := range out.Uploads {
		keys = append(keys, *u.Key)
	}
	return keys
}

// stageOld stages an upload whose last part reached it two hours ago.
func stageOld(t *testing.T, client *s3.Client, folder, bucket, key string) {
	t.Helper()
	up := stageUpload(t, client, folder, bucket, key)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(up.keyDir, *up.id), old, old); err != nil {
		t.Fatal(err)
	}
}

// An upload that no part has reached for -abort-uploads-after is aborted, a younger one
// is kept, and the abort is counted (requirement S2).
func TestAbandonedUploadIsAborted(t *testing.T) {
	setForTest(t, &sweepEvery, 50*time.Millisecond)
	s := newSite(t)
	folder := s.addBucket("bucket1")
	gw := startGateway(t, s.stateDir, s.nas, "-abort-uploads-after", "1h", "-metrics-listen", freePort)
	client := gw.client(rootAccess, rootSecret)
	stageUpload(t, client, folder, "bucket1", "young")
	stageOld(t, client, folder, "bucket1", "old")

	eventually(t, "the abandoned upload aborted", func() error {
		if got := openUploads(t, client, "bucket1"); slices.Contains(got, "old") {
			return fmt.Errorf("uploads %q", got)
		}
		return nil
	})
	if got := openUploads(t, client, "bucket1"); !slices.Equal(got, []string{"young"}) {
		t.Errorf("uploads after the sweep = %q, want only the young one", got)
	}
	status, scrape := httpGet(t, gw.listen["-metrics-listen"], "/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d", status)
	}
	wantLines(t, scrape, "os3q_s3_abandoned_uploads_aborted_total 1")
}

// With -abort-uploads-after 0 no upload is aborted, however old.
func TestNoUploadIsAbortedAtZero(t *testing.T) {
	setForTest(t, &sweepEvery, 50*time.Millisecond)
	s := newSite(t)
	folder := s.addBucket("bucket1")
	client := startGateway(t, s.stateDir, s.nas, "-abort-uploads-after", "0").client(rootAccess, rootSecret)
	stageOld(t, client, folder, "bucket1", "old")

	time.Sleep(10 * sweepEvery)
	if got := openUploads(t, client, "bucket1"); !slices.Equal(got, []string{"old"}) {
		t.Errorf("uploads = %q, want the old one kept", got)
	}
}
