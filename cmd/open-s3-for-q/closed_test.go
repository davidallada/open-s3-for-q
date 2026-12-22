package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// A bucket whose leftovers cannot be repaired is closed. It must not keep
// the other buckets from being served, and the readiness check must name it.
func TestABadBucketDoesNotStopTheOthers(t *testing.T) {
	s := newSite(t)
	s.addBucket("good")
	bad := s.addBucket("bad")
	// An interrupted upload whose restored name is taken: recovery refuses to overwrite.
	for _, d := range []string{"up1", "up1.etag-1" + inProgressSuffix} {
		if err := os.MkdirAll(filepath.Join(bad, ".sgwtmp", "multipart", "somekey", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	gw := s.start()
	client := gw.client(rootAccess, rootSecret)
	if err := put(t, client, "good", "object"); err != nil {
		t.Fatalf("the good bucket is not served: %v", err)
	}
	wantCode(t, put(t, client, "bad", "object"), "NoSuchBucket")

	if status, _ := httpGet(t, gw.admin, "/healthz"); status != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", status)
	}
	if status, body := httpGet(t, gw.admin, "/readyz"); status != http.StatusServiceUnavailable || !strings.Contains(body, "bad") {
		t.Errorf("/readyz = %d %q, want 503 naming the closed bucket", status, body)
	}
}

func TestReadyWhenEveryBucketIsOpen(t *testing.T) {
	s := newSite(t)
	s.addBucket("good")
	if status, body := httpGet(t, s.start().admin, "/readyz"); status != http.StatusOK {
		t.Errorf("/readyz = %d %q, want 200", status, body)
	}
}

// The share of a bucket is away when the service starts (not mounted yet at
// boot, or locked) and comes back later, holding an upload that a kill
// interrupted during CompleteMultipartUpload. The bucket must open again by
// itself, and only after the repair: a retried Complete must produce the
// object (requirement R13).
func TestBucketWhoseShareComesBackIsRepairedBeforeItOpens(t *testing.T) {
	setForTest(t, &reopenEvery, 50*time.Millisecond)
	s := newSite(t)
	folder := s.addBucket("bucket1")
	gw := s.start()
	up := stageUpload(t, gw.client(rootAccess, rootSecret), folder, "bucket1", "big")
	gw.stop()
	// What the kill leaves, as in TestInterruptedCompleteSucceedsAfterRestart.
	if err := os.Rename(filepath.Join(up.keyDir, *up.id), up.claimed); err != nil {
		t.Fatal(err)
	}
	// The share is away.
	away := folder + ".away"
	if err := os.Rename(folder, away); err != nil {
		t.Fatal(err)
	}

	gw = s.start()
	client := gw.client(rootAccess, rootSecret)
	wantCode(t, put(t, client, "bucket1", "object"), "NoSuchBucket")

	// The share comes back.
	if err := os.Rename(away, folder); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the bucket open again after its share came back", func() error {
		_, err := client.HeadBucket(t.Context(), &s3.HeadBucketInput{Bucket: aws.String("bucket1")})
		return err
	})

	if _, err := client.CompleteMultipartUpload(t.Context(), up.complete("bucket1", "big")); err != nil {
		t.Fatalf("retried Complete: %v", err)
	}
	if got := len(objectBody(t, client, "bucket1", "big")); got != up.size {
		t.Fatalf("object is %d bytes after the retried Complete, want %d", got, up.size)
	}
	if status, body := httpGet(t, gw.admin, "/readyz"); status != http.StatusOK {
		t.Errorf("/readyz = %d %q after the bucket opened again, want 200", status, body)
	}
}

// A bucket that closes and opens again while an upload to it is under way stores that upload: the
// repair at the opening leaves its temp file alone.
func TestAnUploadOutlivesAClosedBucket(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	browser := gw.adminClient(t)
	finish := slowUpload(t, gw, key, "bucket1", folder)

	browser.must("DELETE", "/api/v1/buckets/bucket1", nil, nil)
	browser.must("POST", "/api/v1/buckets", registry.Bucket{Name: "bucket1", Space: "bucket1-space", Dir: "folder"}, nil)
	finish()
}

// A removed bucket whose link could not be removed is still served. The timer
// must try again, not wait for the next change in the console.
func TestRemovedBucketThatCouldNotBeStoppedIsStoppedLater(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes links from a read-only directory")
	}
	setForTest(t, &reopenEvery, 50*time.Millisecond)
	s := newSite(t)
	s.addBucket("bucket1")
	gw := s.start()
	client := gw.client(rootAccess, rootSecret)
	linkDir := filepath.Join(s.stateDir, "buckets")
	if err := os.Chmod(linkDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(linkDir, 0o700) })

	if status := gw.adminClient(t).do("DELETE", "/api/v1/buckets/bucket1", nil, nil); status != http.StatusInternalServerError {
		t.Errorf("removing a bucket that could not be stopped = %d, want 500", status)
	}
	if err := os.Chmod(linkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the removed bucket no longer served", func() error {
		_, err := client.HeadBucket(t.Context(), &s3.HeadBucketInput{Bucket: aws.String("bucket1")})
		if err == nil {
			return errors.New("still served")
		}
		return nil
	})
}
