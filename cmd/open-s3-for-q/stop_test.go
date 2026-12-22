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

	"github.com/davidallada/open-s3-for-q/internal/registry"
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

// slowUpload starts an upload of the object slow to the bucket in folder and returns once the server
// has part of its body. finish sends the rest and checks that the object is stored.
func slowUpload(t *testing.T, gw running, key registry.Key, bucket, folder string) (finish func()) {
	t.Helper()
	signed, err := s3.NewPresignClient(gw.client(key.AccessKey, key.SecretKey)).PresignPutObject(t.Context(),
		&s3.PutObjectInput{Bucket: &bucket, Key: aws.String("slow")})
	if err != nil {
		t.Fatal(err)
	}
	body, rest := io.Pipe()
	t.Cleanup(func() { rest.Close() })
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
		resp, err := gw.httpClient().Do(req)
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
	return func() {
		t.Helper()
		if _, err := io.WriteString(rest, second); err != nil {
			t.Fatal(err)
		}
		if answer := <-uploaded; answer != "200 OK" {
			t.Errorf("the upload under way was answered %q; want 200 OK", answer)
		}
		if stored, err := os.ReadFile(filepath.Join(folder, "slow")); err != nil || string(stored) != first+second {
			t.Errorf("the upload under way left %d bytes, %v; want all %d", len(stored), err, len(first+second))
		}
	}
}

// waitClosed waits until addr takes no connection.
func waitClosed(t *testing.T, addr string) {
	t.Helper()
	waitFor(t, addr+" to close", func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})
}

// A stop closes the HTTPS port and the plain one at once, and waits for the uploads under way on both.
func TestAStopClosesBothPortsAtOnce(t *testing.T) {
	s := newSite(t)
	folder1, folder2 := s.addBucket("bkt1", "alice"), s.addBucket("bkt2", "alice")
	key := s.addUser(localUser("alice"))
	https, plain := startTLSGateway(t, s)
	finish1, finish2 := slowUpload(t, https, key, "bkt1", folder1), slowUpload(t, plain, key, "bkt2", folder2)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		https.stop()
	}()
	waitClosed(t, https.addr)
	waitClosed(t, plain.addr)

	finish2()
	finish1()
	<-stopped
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

	finish := slowUpload(t, gw, key, "bkt1", folder) // holds the stop open

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		gw.stop()
	}()
	waitClosed(t, gw.addr)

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
	finish()
	<-stopped
}

// A second server on the same state directory exits before it touches the uploads of the first.
func TestASecondServerLeavesTheFirstAlone(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bkt1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	finish := slowUpload(t, gw, key, "bkt1", folder)

	args := []string{"-state-dir", s.stateDir, "-listen", gw.addr, "-admin-listen", ""}
	err := run(t.Context(), args, func(string) string { return "unused" }, s.nas)
	if err == nil || !strings.Contains(err.Error(), "another server is running on the state directory") {
		t.Errorf("the second server ended with %v; want that another one is running", err)
	}
	finish()
}
