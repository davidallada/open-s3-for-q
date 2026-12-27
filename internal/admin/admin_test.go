package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// adminSID is an administrator's session on the fake NAS of testServer.
const adminSID = "admin-session"

// testServer is the API and console over the registry in a new state directory, on a fake NAS
// where alice is a user. apply is called after each change, as the gateway's would be.
func testServer(t *testing.T, apply func() error) (http.Handler, *registry.Registry, *activity.Log) {
	t.Helper()
	nas := &platform.Fake{AdminSessions: []string{adminSID}}
	nas.SetUser(platform.User{Name: "alice"})
	return testServerOn(t, nas, t.TempDir(), apply)
}

// testServerOn is testServer on the given NAS, over the registry in stateDir if it has one.
func testServerOn(t *testing.T, nas platform.Platform, stateDir string, apply func() error) (http.Handler, *registry.Registry, *activity.Log) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(stateDir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := activity.Open(filepath.Join(stateDir, "activity.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	h := New(reg, nas, stateDir, apply, func() {}, func() *BackupResult { return nil },
		func() map[string]string { return nil }, func() map[string]time.Time { return nil }, history, S3{Scheme: "http", Port: "7070"})
	return h, reg, history
}

// call sends a request with the administrator's session; a body is a form when contentType says so.
func call(t *testing.T, h http.Handler, method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, Path+path, body)
	req.AddCookie(&http.Cookie{Name: "NAS_SID", Value: adminSID})
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const form = "application/x-www-form-urlencoded"

// failingSessions is a NAS whose login program fails, as it does with an error on its stderr.
type failingSessions struct{ *platform.Fake }

func (failingSessions) AdminSession(context.Context, string) (bool, error) {
	return false, errors.New("login.cgi could not check the session: stderr-detail")
}

// A failed session check is logged, and the client, not logged in yet, gets no part of it.
func TestFailedSessionCheckIsNotShown(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h := New(nil, failingSessions{&platform.Fake{}}, t.TempDir(), nil, nil, nil, nil, nil, nil, S3{})
	for _, path := range []string{"/api/v1/state", "/"} {
		t.Run(path, func(t *testing.T) {
			logged.Reset()
			req := httptest.NewRequest(http.MethodGet, Path+path, nil)
			req.AddCookie(&http.Cookie{Name: "NAS_SID", Value: "sid"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "stderr-detail") {
				t.Errorf("GET %s = %d with the login program's error in the body; want 500 without it:\n%s", path, rec.Code, rec.Body)
			}
			if !strings.Contains(logged.String(), "stderr-detail") {
				t.Errorf("GET %s did not log the login program's error; log: %q", path, logged.String())
			}
		})
	}
}

// A key saved while apply fails comes back with its secret and the failure: the API shows a
// secret only here, so without it the saved key would be a credential nobody holds.
func TestAPIKeySavedButNotAppliedKeepsItsSecret(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return errors.New("bucket x: read-only") })
	rec := call(t, h, "POST", "/api/v1/keys", "application/json", strings.NewReader(`{"user":"alice"}`))
	var got struct {
		SecretKey string `json:"secret_key"`
		Warning   string `json:"warning"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if keys := reg.State().Keys; rec.Code != http.StatusOK || len(keys) != 1 || got.SecretKey != keys[0].SecretKey || !strings.Contains(got.Warning, "bucket x: read-only") {
		t.Errorf("POST /api/v1/keys while apply fails = %d %s with %d keys saved; want 200 with the saved key's secret and the apply failure", rec.Code, rec.Body, len(keys))
	}
}

// Two changes sent together onto one folder, a bucket and another bucket or the backup: exactly one
// is saved. Each waits for the change before it, and is checked against what that change saved.
func TestOverlappingFoldersSentTogetherOneIsSaved(t *testing.T) {
	for name, second := range map[string]struct{ path, contentType, body string }{
		"bucket": {"/api/v1/buckets", "application/json", `{"name":"second","space":"here","dir":"f"}`},
		"backup": {"/backup", form, url.Values{"folder": {"Share/f"}, "password": {"a long password"}, "confirm": {"a long password"}, "keep": {"30"}}.Encode()},
	} {
		t.Run(name, func(t *testing.T) {
			share := t.TempDir()
			if err := os.Mkdir(filepath.Join(share, "f"), 0o755); err != nil {
				t.Fatal(err)
			}
			held, release := make(chan struct{}), make(chan struct{})
			applied := 0
			apply := func() error { // called with the change lock held
				if applied++; applied == 1 {
					close(held)
					<-release
				}
				return nil
			}
			nas := &platform.Fake{AdminSessions: []string{adminSID}, ShareList: []platform.Share{{Name: "Share", Path: share}}}
			h, reg, _ := testServerOn(t, nas, t.TempDir(), apply)
			// A change whose apply is held keeps the next two waiting for the lock.
			codes := make(chan int, 3)
			go func() {
				codes <- call(t, h, "POST", "/api/v1/spaces", "application/json", strings.NewReader(fmt.Sprintf(`{"name":"here","path":%q}`, share))).Code
			}()
			<-held
			go func() {
				codes <- call(t, h, "POST", "/api/v1/buckets", "application/json", strings.NewReader(`{"name":"first","space":"here","dir":"f"}`)).Code
			}()
			go func() {
				codes <- call(t, h, "POST", second.path, second.contentType, strings.NewReader(second.body)).Code
			}()
			time.Sleep(100 * time.Millisecond) // both are sent, and wait for the lock
			close(release)
			saved := -1 // the space
			for range 3 {
				if code := <-codes; code < 400 {
					saved++
				}
			}
			st := reg.State()
			if saved != 1 || len(st.Buckets) != 1 && st.Backup == nil {
				t.Errorf("%d of two changes onto one folder saved, leaving buckets %v and backup %v; want one", saved, st.Buckets, st.Backup)
			}
		})
	}
}

func TestAPIBodyOverTheCapIsTooLargeAndTrailingDataIsRefused(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return nil })
	for _, c := range []struct {
		name, body string
		want       int
	}{
		{"a body over 1 MiB", `{"user":"alice","label":"` + strings.Repeat("x", 1<<20) + `"}`, http.StatusRequestEntityTooLarge},
		{"a second JSON value", `{"user":"alice"}{"user":"alice"}`, http.StatusBadRequest},
		{"trailing garbage", `{"user":"alice"} x`, http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			if rec := call(t, h, "POST", "/api/v1/keys", "application/json", strings.NewReader(c.body)); rec.Code != c.want {
				t.Errorf("POST /api/v1/keys with %s = %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
			}
		})
	}
	if keys := reg.State().Keys; len(keys) != 0 {
		t.Errorf("refused bodies saved %d keys, want none", len(keys))
	}
}

// A state directory that is away is our failure, not a wrong request: a space, a bucket and a backup
// folder, each checked against it, are answered 500.
func TestStateDirectoryAwayIsNotABadRequest(t *testing.T) {
	share, stateDir := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "f"), 0o755); err != nil {
		t.Fatal(err)
	}
	nas := &platform.Fake{AdminSessions: []string{adminSID}, ShareList: []platform.Share{{Name: "Share", Path: share}}}
	h, reg, _ := testServerOn(t, nas, stateDir, func() error { return nil })
	if err := reg.AddSpace(registry.Space{Name: "here", Path: share}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stateDir, stateDir+".away"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, contentType, body string }{
		{"/api/v1/spaces", "application/json", fmt.Sprintf(`{"name":"new","path":%q}`, share)},
		{"/api/v1/buckets", "application/json", `{"name":"new","space":"here","dir":"f"}`},
		{"/backup", form, url.Values{"folder": {"Share/f"}, "password": {"a long password"}, "confirm": {"a long password"}, "keep": {"30"}}.Encode()},
	} {
		t.Run(c.path, func(t *testing.T) {
			if rec := call(t, h, "POST", c.path, c.contentType, strings.NewReader(c.body)); rec.Code != http.StatusInternalServerError {
				t.Errorf("POST %s while the state directory is away = %d, want 500:\n%s", c.path, rec.Code, rec.Body)
			}
		})
	}
}

// A request that leaves out what it sets is refused and changes nothing: a key that is off stays off,
// and a space keeps its users.
func TestAPIRequestWithoutItsFieldChangesNothing(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return nil })
	if err := reg.AddSpace(registry.Space{Name: "here", Path: t.TempDir(), Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	key, err := reg.CreateKey("alice", "", registry.FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetKeyOff(key.AccessKey, true); err != nil {
		t.Fatal(err)
	}
	users, off := "/api/v1/spaces/here/users", "/api/v1/keys/"+key.AccessKey+"/off"
	for path, bodies := range map[string][]string{users: {`{}`, `{"users":null}`}, off: {`{}`, `{"off":null}`}} {
		for _, body := range bodies {
			t.Run(filepath.Base(path)+" "+body, func(t *testing.T) {
				if rec := call(t, h, "PUT", path, "application/json", strings.NewReader(body)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The request has no ") {
					t.Errorf("PUT %s with %s = %d %s, want 400 and what is missing", path, body, rec.Code, rec.Body)
				}
			})
		}
	}
	st := reg.State()
	if len(st.Spaces[0].Users) != 1 || !st.Keys[0].Off {
		t.Errorf("after the refused requests the space's users are %q and the key is off: %v; want alice and true", st.Spaces[0].Users, st.Keys[0].Off)
	}

	// The empty list and false are values, not missing fields.
	for path, body := range map[string]string{users: `{"users":[]}`, off: `{"off":false}`} {
		if rec := call(t, h, "PUT", path, "application/json", strings.NewReader(body)); rec.Code != http.StatusOK {
			t.Errorf("PUT %s with %s = %d %s, want 200", path, body, rec.Code, rec.Body)
		}
	}
	if st := reg.State(); len(st.Spaces[0].Users) != 0 || st.Keys[0].Off {
		t.Errorf("after an empty list and false the space's users are %q and the key is off: %v; want none and false", st.Spaces[0].Users, st.Keys[0].Off)
	}
}

// A page names its stylesheet and script by their content, so that after an upgrade a browser does not
// use the ones it kept: going back to a page, it takes them without asking.
func TestPagesNameStaticFilesByContent(t *testing.T) {
	h, _, _ := testServer(t, func() error { return nil })
	page := call(t, h, "GET", "/", "", nil).Body.String()
	for _, file := range []string{"/static/console.css", "/static/console.js"} {
		_, after, _ := strings.Cut(page, `"`+Path+file+"?")
		hash, _, _ := strings.Cut(after, `"`)
		if etag := call(t, h, "GET", file+"?"+hash, "", nil).Header().Get("ETag"); hash == "" || etag != `"`+hash+`"` {
			t.Errorf("the page has %s?%s, whose ETag is %s; want the same hash in both", file, hash, etag)
		}
	}
}

// A static file is sent again only when it is not the one the browser has: the browser asks each time,
// so an upgrade's files are used at once.
func TestStaticFilesAreSentOnce(t *testing.T) {
	h, _, _ := testServer(t, func() error { return nil })
	get := func(path, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", Path+path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	etags := map[string]string{}
	for _, path := range []string{"/static/console.css", "/static/console.js", "/static/fonts/Mulish-Variable.woff2"} {
		first := get(path, "")
		etag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || etag == "" || first.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("GET %s = %d, ETag %q, Cache-Control %q; want 200, an ETag and no-cache", path, first.Code, etag, first.Header().Get("Cache-Control"))
		}
		if again := get(path, etag); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Errorf("GET %s with its ETag = %d with %d bytes, want 304 with none", path, again.Code, again.Body.Len())
		}
		if other := get(path, `"of another version"`); other.Code != http.StatusOK || other.Body.Len() != first.Body.Len() {
			t.Errorf("GET %s with another version's ETag = %d with %d bytes, want 200 with the file", path, other.Code, other.Body.Len())
		}
		etags[etag] = path
	}
	if len(etags) != 3 {
		t.Errorf("three files have the ETags %v, want one each", etags)
	}
}
