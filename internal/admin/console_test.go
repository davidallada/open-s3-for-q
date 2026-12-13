package admin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// dict pairs names with values, and refuses what is not pairs with string names.
func TestDict(t *testing.T) {
	got, err := dict("title", "Spaces", "count", 2)
	if want := map[string]any{"title": "Spaces", "count": 2}; err != nil || !maps.Equal(got, want) {
		t.Errorf("dict(title, Spaces, count, 2) = %v, %v; want %v", got, err, want)
	}
	for _, args := range [][]any{{"title"}, {"title", "Spaces", "sub"}, {1, "Spaces"}} {
		if got, err := dict(args...); err == nil {
			t.Errorf("dict(%v) = %v, want an error", args, got)
		}
	}
}

// Sizes are in decimal units, as the NAS shows them, with one decimal below 10.
func TestSize(t *testing.T) {
	for n, want := range map[uint64]string{
		0:                   "0 B",
		999:                 "999 B",
		1000:                "1.0 KB",
		3_800_000_000:       "3.8 GB",
		4_470_000_000_000:   "4.5 TB",
		102_337_000_000_000: "102 TB",
		9_999:               "10 KB",
		999_999:             "1.0 MB",
		9_999_000_000:       "10 GB",
	} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q, want %q", n, got, want)
		}
	}
}

// A hand-written registry can hold a bucket on a space it does not have. Every page still opens and
// lists the bucket, and its folder, which is nowhere, takes no folder from the pickers.
func TestConsoleShowsBucketWhoseSpaceIsMissing(t *testing.T) {
	share := t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "f"), 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	// Its folder, joined onto no space's path, would be the whole share.
	registryJSON := fmt.Sprintf(`{"spaces":[{"name":"here","path":%q}],"buckets":[{"name":"orphan","space":"gone","dir":%q}]}`, share, share)
	if err := os.WriteFile(filepath.Join(stateDir, "registry.json"), []byte(registryJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	nas := &platform.Fake{AdminSessions: []string{adminSID}, ShareList: []platform.Share{{Name: "Share", Path: share}}}
	h, _, _ := testServerOn(t, nas, stateDir, func() error { return nil })
	for _, p := range pages {
		if rec := call(t, h, "GET", p.Path, "", nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s with a bucket whose space is missing = %d, want 200", p.Path, rec.Code)
		}
	}
	for path, want := range map[string]string{
		"/buckets":                  `buckets?edit=orphan">orphan</a>`,
		"/buckets?edit=orphan":      "Bucket in the space gone",
		"/buckets?new=1&space=here": ">f</option>",
		"/backup?set=1":             ">Share/f</option>",
	} {
		if rec := call(t, h, "GET", path, "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s with a bucket whose space is missing = %d, want 200 and %q:\n%s", path, rec.Code, want, rec.Body)
		}
	}
}

// Add NAS user from a form that names a space removed since changes nothing: not the spaces before it either.
func TestConsoleAddUserToAGoneSpaceChangesNothing(t *testing.T) {
	h, reg, history := testServer(t, func() error { return nil })
	if err := reg.AddSpace(registry.Space{Name: "a", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	rec := call(t, h, "POST", "/users", form, strings.NewReader(url.Values{"add": {"1"}, "name": {"alice"}, "spaces": {"a", "b"}}.Encode()))
	if a, _ := reg.State().Space("a"); rec.Code != http.StatusNotFound || len(a.Users) != 0 || len(history.List()) != 0 {
		t.Errorf("adding alice to a and the gone b = %d, a lists %v, %d Activity entries; want 404 and no change", rec.Code, a.Users, len(history.List()))
	}
}

// lookupFailsLater is a NAS that finds alice once, and then cannot look up users.
type lookupFailsLater struct {
	*platform.Fake
	looked bool
}

func (n *lookupFailsLater) LookupUser(ctx context.Context, name string) (platform.User, error) {
	if n.looked {
		return platform.User{}, errors.New("lookup-failed")
	}
	n.looked = true
	return n.Fake.LookupUser(ctx, name)
}

// A key saved but not applied says so, even when the page then cannot look up a user: an error is never dropped.
func TestConsoleNewKeyNotAppliedSaysSoWhenTheLookupFails(t *testing.T) {
	nas := &lookupFailsLater{Fake: &platform.Fake{AdminSessions: []string{adminSID}}}
	nas.SetUser(platform.User{Name: "alice"})
	h, _, _ := testServerOn(t, nas, t.TempDir(), func() error { return errors.New("apply-failed") })
	body := call(t, h, "POST", "/keys", form, strings.NewReader(url.Values{"key": {"alice"}}.Encode())).Body.String()
	if !strings.Contains(body, "apply-failed") || !strings.Contains(body, "lookup-failed") {
		t.Errorf("the page after a key saved but not applied, and a failed lookup, does not name both failures:\n%s", body)
	}
}

// The errors from the NAS, from a form that cannot be read and for a visitor not logged in are
// sentences to the owner, as console-design.md says, not a program's "verb "name":".
func TestErrorsAreSentences(t *testing.T) {
	nas := &lookupFailsLater{Fake: &platform.Fake{AdminSessions: []string{adminSID}}, looked: true}
	h, reg, _ := testServerOn(t, nas, t.TempDir(), func() error { return nil })
	if _, err := reg.CreateKey("alice", "", registry.FullAccess); err != nil {
		t.Fatal(err)
	}
	alert := regexp.MustCompile(`role="alert">[A-Z][^<]*\.</`)
	for _, tc := range []struct {
		why, path, contentType, body string
	}{
		{"a page that looks up the users", "/users", "", ""},
		{"Create key", "/keys", form, url.Values{"key": {"alice"}}.Encode()},
		{"a form that cannot be read", "/users", form, "name=%zz"},
	} {
		method := "GET"
		if tc.body != "" {
			method = "POST"
		}
		if body := call(t, h, method, tc.path, tc.contentType, strings.NewReader(tc.body)).Body.String(); !alert.MatchString(body) {
			t.Errorf("%s: no error is a sentence:\n%s", tc.why, body)
		}
	}
	req := httptest.NewRequest("GET", Path+"/api/v1/state", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if want := `{"error":"Log in to the NAS as an administrator first."}`; strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("the API without a session answers %s, want %s", rec.Body, want)
	}
}

func TestConsoleFormOverTheCapIsTooLarge(t *testing.T) {
	h, _, _ := testServer(t, func() error { return nil })
	rec := call(t, h, "POST", "/users", form, strings.NewReader("name="+strings.Repeat("x", 1<<20)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /users with a form over 1 MiB = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}
