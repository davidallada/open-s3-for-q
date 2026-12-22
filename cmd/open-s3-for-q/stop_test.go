package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// waitFor polls until ok, and fails the test if it never is.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting for %s", what)
		}
	}
}

// A stop waits for the transfers under way, and the console answers meanwhile. A change made then
// is applied like any other: no bucket is closed under the transfer, and an upload is stored.
func TestAChangeWhileStoppingKeepsTheBuckets(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bkt1", "alice")
	s.addBucket("bkt2", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	browser := gw.adminClient(t)

	// An upload that has sent part of its body holds the stop open.
	signed, err := s3.NewPresignClient(gw.client(key.AccessKey, key.SecretKey)).PresignPutObject(t.Context(),
		&s3.PutObjectInput{Bucket: aws.String("bkt1"), Key: aws.String("slow")})
	if err != nil {
		t.Fatal(err)
	}
	body, rest := io.Pipe()
	defer rest.Close()
	req, err := http.NewRequestWithContext(t.Context(), signed.Method, signed.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = signed.SignedHeader.Clone()
	// The first half is large enough to leave the client's write buffer.
	first, second := strings.Repeat("a", 1<<20), "the rest"
	req.ContentLength = int64(len(first) + len(second))
	uploaded := make(chan string, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			uploaded <- err.Error()
			return
		}
		resp.Body.Close()
		uploaded <- resp.Status
	}()
	if _, err := io.WriteString(rest, first); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the upload to reach its folder", func() bool {
		temps, _ := os.ReadDir(filepath.Join(folder, ".sgwtmp"))
		return len(temps) > 0
	})

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		gw.stop()
	}()
	waitFor(t, "the S3 port to close", func() bool {
		conn, err := net.Dial("tcp", gw.addr)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})

	var out any
	if status := browser.do("PUT", "/api/v1/spaces/bkt2-space/users", map[string][]string{"users": {}}, &out); status != http.StatusOK {
		t.Errorf("a change made while stopping = %d, %v; want 200", status, out)
	}
	browser.page("/activity", "bkt2-space")
	if _, activity := browser.get("/activity"); strings.Contains(activity, "is not served") {
		t.Errorf("Activity says a bucket is not served after a change made while stopping:\n%s", activity)
	}

	select {
	case <-stopped:
		t.Error("the server stopped before the upload ended, so the change was not made while stopping")
	default:
	}
	if _, err := io.WriteString(rest, second); err != nil {
		t.Fatal(err)
	}
	if answer := <-uploaded; answer != "200 OK" {
		t.Errorf("the upload under way at the stop was answered %q; want 200 OK", answer)
	}
	<-stopped
	if stored, err := os.ReadFile(filepath.Join(folder, "slow")); err != nil || string(stored) != first+second {
		t.Errorf("the upload under way at the stop left %d bytes, %v; want all %d", len(stored), err, len(first+second))
	}
}
