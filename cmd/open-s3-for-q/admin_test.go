package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// adminSID is the NAS session of an administrator on the fake NAS of a site.
const adminSID = "admin-session"

// adminClient talks to the admin API as a browser that is logged in to the
// NAS: it sends the NAS's session cookie. An empty sid sends none.
type adminClient struct {
	t    *testing.T
	base string
	sid  string
}

func (g running) adminClient(t *testing.T) adminClient {
	return adminClient{t: t, base: "http://" + g.admin + admin.Path, sid: adminSID}
}

// request is a request for path, below the console's base.
func (c adminClient) request(method, path string, body io.Reader) *http.Request {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.base+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	return req
}

// form is a request that sends fields as the console's forms do.
func (c adminClient) form(method, path string, fields url.Values) *http.Request {
	req := c.request(method, path, strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

// send sends the request with the session cookie and returns the answer with its body read;
// redirects are followed, the cookie with them.
func (c adminClient) send(req *http.Request) (*http.Response, string) {
	c.t.Helper()
	return c.sendVia(http.DefaultClient, req)
}

// dontFollow returns a redirect as the answer instead of following it.
var dontFollow = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (c adminClient) sendVia(client *http.Client, req *http.Request) (*http.Response, string) {
	c.t.Helper()
	if c.sid != "" {
		req.AddCookie(&http.Cookie{Name: "NAS_SID", Value: c.sid})
	}
	resp, err := client.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return resp, string(body)
}

// do sends one request and returns the status; a 200 answer is decoded into out when out is not nil.
func (c adminClient) do(method, path string, in, out any) int {
	c.t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		c.t.Fatal(err)
	}
	resp, answer := c.send(c.request(method, path, bytes.NewReader(body)))
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal([]byte(answer), out); err != nil {
			c.t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func (c adminClient) must(method, path string, in, out any) {
	c.t.Helper()
	if status := c.do(method, path, in, out); status != http.StatusOK {
		c.t.Fatalf("%s %s = %d, want 200", method, path, status)
	}
}

// R11: starting from an empty registry, an administrator registers a space and
// a bucket, puts a user on the access list and makes a key, and the key works
// over S3 at once. Taking the user off the list, and revoking the key, also
// take effect at once.
func TestAdminChangesReachTheRunningGateway(t *testing.T) {
	s := newSite(t)
	s.nas.SetUser(localUser("alice"))
	share := t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	gw := s.start()
	browser := gw.adminClient(t)

	browser.must("POST", "/api/v1/spaces", registry.Space{Name: "ssd", Path: share}, nil)
	browser.must("POST", "/api/v1/buckets", registry.Bucket{Name: "made-by-admin", Space: "ssd", Dir: "folder"}, nil)
	browser.must("PUT", "/api/v1/spaces/ssd/users", map[string][]string{"users": {"alice"}}, nil)
	var key registry.Key
	browser.must("POST", "/api/v1/keys", map[string]string{"user": "alice"}, &key)

	alice := gw.client(key.AccessKey, key.SecretKey)
	if err := put(t, alice, "made-by-admin", "object"); err != nil {
		t.Fatalf("PutObject with the new key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(share, "folder", "object")); err != nil {
		t.Errorf("the object is not in the registered folder: %v", err)
	}

	if state := browser.state(); len(state.Keys) != 1 || state.Keys[0].AccessKey != key.AccessKey || state.Keys[0].SecretKey != "" {
		t.Errorf("state lists %d keys, or shows a secret; want the one key without its secret", len(state.Keys))
	}

	browser.must("PUT", "/api/v1/spaces/ssd/users", map[string][]string{"users": {}}, nil)
	wantCode(t, put(t, alice, "made-by-admin", "off-the-list"), "AccessDenied")
	browser.must("PUT", "/api/v1/spaces/ssd/users", map[string][]string{"users": {"alice"}}, nil)
	browser.must("DELETE", "/api/v1/keys/"+key.AccessKey, nil, nil)
	wantCode(t, put(t, alice, "made-by-admin", "revoked"), "InvalidAccessKeyId")

	browser.must("DELETE", "/api/v1/buckets/made-by-admin", nil, nil)
	wantCode(t, put(t, gw.client(rootAccess, rootSecret), "made-by-admin", "unregistered"), "NoSuchBucket")
	if _, err := os.Stat(filepath.Join(share, "folder", "object")); err != nil {
		t.Errorf("removing the bucket touched its files: %v", err)
	}
}

// A key's label is kept and listed, so the administrator knows later what uses the key.
func TestAdminKeyLabel(t *testing.T) {
	s := newSite(t)
	s.nas.SetUser(localUser("alice"))
	browser := s.start().adminClient(t)

	browser.must("POST", "/api/v1/keys", map[string]string{"user": "alice", "label": "backups from the laptop"}, nil)

	if keys := browser.state().Keys; len(keys) != 1 || keys[0].Label != "backups from the laptop" {
		t.Errorf("state lists keys %+v, want one with the label", keys)
	}
}

// R11: the admin API is open only to a browser that is logged in to the NAS
// as an administrator.
func TestAdminAPINeedsAnAdministrator(t *testing.T) {
	s := newSite(t)
	s.nas.AdminSessions = append(s.nas.AdminSessions, "other-admin-session")
	browser := s.start().adminClient(t)

	for _, sid := range []string{"", "session-of-a-plain-user", "made-up"} {
		t.Run("session "+sid, func(t *testing.T) {
			browser := browser.in(t)
			browser.sid = sid
			if status := browser.do("GET", "/api/v1/state", nil, nil); status != http.StatusUnauthorized {
				t.Errorf("state with session %q = %d, want 401", sid, status)
			}
			if status := browser.do("POST", "/api/v1/keys", map[string]string{"user": "alice"}, nil); status != http.StatusUnauthorized {
				t.Errorf("create key with session %q = %d, want 401", sid, status)
			}
		})
	}
	browser.sid = adminSID
	browser.must("GET", "/api/v1/state", nil, nil)

	// The NAS keeps its session under either of two cookie names.
	browser.sid = "made-up"
	req := browser.request("GET", "/api/v1/state", nil)
	req.AddCookie(&http.Cookie{Name: "QTS_SSID", Value: "other-admin-session"})
	if resp, _ := browser.send(req); resp.StatusCode != http.StatusOK {
		t.Errorf("state with the session in QTS_SSID = %d, want 200", resp.StatusCode)
	}
}

// What the API refuses, and with which status.
func TestAdminAPIRefusals(t *testing.T) {
	s := newSite(t)
	s.nas.SetUser(localUser("alice"))
	s.addBucket("existing")
	gw := s.start()
	browser := gw.adminClient(t)
	share := t.TempDir()
	existingShare := s.reg.State().Spaces[0].Path
	// Folders in the existing space: one that leaves the share through a link, one inside the
	// bucket's folder, and one that a bucket may have.
	if err := os.Symlink(share, filepath.Join(existingShare, "way-out")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"folder/inner", "free"} {
		if err := os.Mkdir(filepath.Join(existingShare, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside, err := filepath.Rel(existingShare, share)
	if err != nil {
		t.Fatal(err)
	}

	// A share another S3 app serves carries that app's marker attribute; most shares carry only
	// its metadata attribute, which marks nothing.
	otherAppShare, plainShare := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(otherAppShare, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, attr := range map[string]string{otherAppShare: platform.OtherS3AppAttr, plainShare: "user.swift.metadata"} {
		if err := syscall.Setxattr(dir, attr, []byte("{}"), 0); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, method, path string
		in                 any
		want               int
	}{
		{"space on a share another S3 app serves", "POST", "/api/v1/spaces", registry.Space{Name: "other", Path: otherAppShare}, 400},
		{"space inside a share another S3 app serves", "POST", "/api/v1/spaces", registry.Space{Name: "other", Path: filepath.Join(otherAppShare, "inside")}, 400},
		{"space whose path is missing", "POST", "/api/v1/spaces", registry.Space{Name: "x", Path: filepath.Join(share, "missing")}, 400},
		{"bucket whose folder is missing", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: "missing"}, 400},
		{"bucket outside its space", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: outside}, 400},
		{"bucket in an unknown space", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "nope", Dir: "folder"}, 400},
		{"bucket folder that is a link out of the share", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: "way-out"}, 400},
		{"second bucket on the same folder", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: "folder"}, 400},
		{"bucket inside another bucket's folder", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: "folder/inner"}, 400},
		{"bucket on the space's own folder", "POST", "/api/v1/buckets", registry.Bucket{Name: "newbucket", Space: "existing-space", Dir: "."}, 400},
		{"space on the state directory", "POST", "/api/v1/spaces", registry.Space{Name: "state", Path: s.stateDir}, 400},
		{"space around the state directory", "POST", "/api/v1/spaces", registry.Space{Name: "state", Path: filepath.Dir(s.stateDir)}, 400},
		{"space name that is a path", "POST", "/api/v1/spaces", registry.Space{Name: "a/delete", Path: share}, 400},
		{"space name with a URL character", "POST", "/api/v1/spaces", registry.Space{Name: "a#b", Path: share}, 400},
		{"bucket name taken", "POST", "/api/v1/buckets", registry.Bucket{Name: "existing", Space: "existing-space", Dir: "free"}, 400},
		{"key for an unknown NAS user", "POST", "/api/v1/keys", map[string]string{"user": "ghost"}, 400},
		// Ignored, a misspelt "access" would give the key full access.
		{"unknown field", "POST", "/api/v1/keys", map[string]string{"user": "alice", "acces": "read"}, 400},
		{"space that still has a bucket", "DELETE", "/api/v1/spaces/existing-space", nil, 400},
		{"unknown space", "PUT", "/api/v1/spaces/nope/users", map[string][]string{"users": {}}, 404},
		{"unknown bucket", "DELETE", "/api/v1/buckets/nope", nil, 404},
		{"unknown key", "DELETE", "/api/v1/keys/NOPE", nil, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			browser := browser.in(t)
			if got := browser.do(tc.method, tc.path, tc.in, nil); got != tc.want {
				t.Errorf("%s: %s %s = %d, want %d", tc.name, tc.method, tc.path, got, tc.want)
			}
		})
	}

	// A page on another site cannot use the administrator's session.
	req := browser.request("DELETE", "/api/v1/buckets/existing", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if resp, _ := browser.send(req); resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site DELETE = %d, want 403", resp.StatusCode)
	}
	// Behind the NAS's web server the request names us as its host; the server says which host
	// the browser asked for. A form on the NAS's own pages must pass, one on another site must not.
	for origin, want := range map[string]int{"https://nas.example": http.StatusNotFound, "https://evil.example": http.StatusForbidden} {
		t.Run(strings.TrimPrefix(origin, "https://"), func(t *testing.T) {
			browser := browser.in(t)
			req := browser.request("DELETE", "/api/v1/buckets/no-such-bucket", nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("X-Forwarded-Host", "nas.example")
			if resp, _ := browser.send(req); resp.StatusCode != want {
				t.Errorf("DELETE from a page on %s, forwarded for nas.example = %d, want %d", origin, resp.StatusCode, want)
			}
		})
	}
	if state := browser.state(); len(state.Buckets) != 1 || len(state.Spaces) != 1 {
		t.Errorf("the registry has %d buckets and %d spaces after the refused calls, want 1 and 1", len(state.Buckets), len(state.Spaces))
	}
	// The other app's metadata attribute alone does not mark a share as served by it: most shares carry it.
	browser.must("POST", "/api/v1/spaces", registry.Space{Name: "plain", Path: plainShare}, nil)
}

// in is c for the subtest t.
func (c adminClient) in(t *testing.T) adminClient {
	c.t = t
	return c
}

// get loads a page and returns the status and the HTML, redirects followed.
func (c adminClient) get(path string) (int, string) {
	c.t.Helper()
	resp, body := c.send(c.request("GET", path, nil))
	return resp.StatusCode, body
}

// A change that cannot be applied must not be reported as done, and its
// bucket must not come back with the old, wider access.
func TestFailedAccessChangeClosesTheBucket(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bkt1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	alice := gw.client(key.AccessKey, key.SecretKey)
	if err := put(t, alice, "bkt1", "before"); err != nil {
		t.Fatal(err)
	}
	browser := gw.adminClient(t)

	// The share is away (locked or not mounted) while alice is taken off the list.
	if err := os.Rename(folder, folder+".away"); err != nil {
		t.Fatal(err)
	}
	if status := browser.do("PUT", "/api/v1/spaces/bkt1-space/users", map[string][]string{"users": {}}, nil); status != http.StatusInternalServerError {
		t.Errorf("a change that could not be applied = %d, want 500", status)
	}
	if err := os.Rename(folder+".away", folder); err != nil {
		t.Fatal(err)
	}
	if err := put(t, alice, "bkt1", "after-removal"); err == nil {
		t.Fatal("alice still writes after she was taken off the access list")
	}

	// The next change that can be applied opens the bucket again, with the new list.
	browser.must("PUT", "/api/v1/spaces/bkt1-space/users", map[string][]string{"users": {"alice"}}, nil)
	if err := put(t, alice, "bkt1", "back-on-the-list"); err != nil {
		t.Errorf("alice, back on the list after a change that applied: %v", err)
	}
}

// The backend changes the working directory, so paths given relative to the
// start directory must be fixed before that.
func TestRelativeStateDir(t *testing.T) {
	start := t.TempDir()
	t.Chdir(start)
	if err := os.Mkdir("state", 0o700); err != nil {
		t.Fatal(err)
	}
	nas := &platform.Fake{AdminSessions: []string{adminSID}}
	browser := startGateway(t, "state", nas).adminClient(t)
	browser.must("POST", "/api/v1/spaces", registry.Space{Name: "ssd", Path: t.TempDir()}, nil)
	saved, err := registry.Open(filepath.Join(start, "state", "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if spaces := saved.State().Spaces; len(spaces) != 1 || spaces[0].Name != "ssd" {
		t.Errorf("the state directory below the start directory holds spaces %+v, want ssd", spaces)
	}
}
