package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// consoleSite is a site whose fake NAS has accounts and shares to pick from:
// alice, bob and carol; the shares Docs, Media (with the folders photos and
// videos) and Old-S3, which the NAS vendor's own S3 app serves. It returns where the shares are.
func consoleSite(t *testing.T) (*site, string) {
	t.Helper()
	s := newSite(t)
	for _, name := range []string{"alice", "bob", "carol"} {
		s.nas.SetUser(localUser(name))
	}
	root := t.TempDir()
	for _, dir := range []string{"Docs", "Media/photos", "Media/videos", "Old-S3"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Setxattr(filepath.Join(root, "Old-S3"), platform.OtherS3AppAttr, []byte("{}"), 0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Docs", "Media", "Old-S3"} {
		s.nas.ShareList = append(s.nas.ShareList, platform.Share{Name: name, Path: filepath.Join(root, name)})
	}
	return s, root
}

// submit posts a form as the console's forms do. A redirect is not followed; its target is returned.
func (c adminClient) submit(path string, fields url.Values) (status int, body, location string) {
	c.t.Helper()
	resp, body := c.sendVia(dontFollow, c.form("POST", path, fields))
	return resp.StatusCode, body, resp.Header.Get("Location")
}

// done submits a form that must succeed, and returns the page it leads to.
func (c adminClient) done(path string, fields url.Values) string {
	c.t.Helper()
	status, body, location := c.submit(path, fields)
	if status != http.StatusSeeOther {
		c.t.Fatalf("POST %s %v = %d, want 303:\n%s", path, fields, status, body)
	}
	status, body = c.get(strings.TrimPrefix(location, admin.Path))
	if status != http.StatusOK {
		c.t.Fatalf("GET %s after POST %s = %d", location, path, status)
	}
	return body
}

// page loads a page that must answer 200 and show each of want.
func (c adminClient) page(path string, want ...string) string {
	c.t.Helper()
	status, body := c.get(path)
	if status != http.StatusOK {
		c.t.Fatalf("GET %s = %d, want 200:\n%s", path, status, body)
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			c.t.Errorf("GET %s does not show %q", path, w)
		}
	}
	return body
}

// formPost is a form to post: the path it goes to, and its fields.
type formPost struct {
	path   string
	fields url.Values
}

// collect loads each of gets, which must answer 200, and posts each of posts, and returns the
// pages by the request that gave them.
func (c adminClient) collect(gets []string, posts []formPost) map[string]string {
	c.t.Helper()
	pages := map[string]string{}
	for _, path := range gets {
		pages["GET "+path] = c.page(path)
	}
	for _, post := range posts {
		_, body, _ := c.submit(post.path, post.fields)
		pages["POST "+post.path+" "+post.fields.Encode()] = body
	}
	return pages
}

func (c adminClient) state() registry.State {
	c.t.Helper()
	var state registry.State
	c.must("GET", "/api/v1/state", nil, &state)
	return state
}

// R11: a visitor without an administrator's NAS session sees nothing of the
// registry on any page, and cannot post a form.
func TestConsoleNeedsAnAdministrator(t *testing.T) {
	s := newSite(t)
	s.addBucket("private-bucket", "alice")
	browser := s.start().adminClient(t)
	stranger := browser
	stranger.sid = ""

	for _, path := range []string{"/", "/users", "/spaces", "/buckets", "/activity", "/backup", "/about", "/buckets?edit=private-bucket"} {
		t.Run(path, func(t *testing.T) {
			browser, stranger := browser.in(t), stranger.in(t)
			status, body := stranger.get(path)
			if status != http.StatusOK || !strings.Contains(body, "Log in to the NAS") || strings.Contains(body, "private-bucket") || strings.Contains(body, "alice") {
				t.Errorf("GET %s without a NAS session = %d, want 200 with the hint and nothing of the registry:\n%s", path, status, body)
			}
			browser.page(path, `aria-current="page"`)
		})
	}
	if status, _, _ := stranger.submit("/buckets/remove", url.Values{"remove": {"private-bucket"}}); status != http.StatusUnauthorized {
		t.Errorf("a form posted without a NAS session = %d, want 401", status)
	}
	if len(browser.state().Buckets) != 1 {
		t.Error("a form posted without a NAS session removed the bucket")
	}
}

// About names the app's license and where the package keeps the third-party
// notices that scripts/build-qpkg.sh puts beside the binary.
func TestConsoleAboutGivesTheLicenseAndNotices(t *testing.T) {
	browser := newSite(t).start().adminClient(t)
	browser.page("/about",
		"<dt>License</dt><dd>Apache-2.0</dd>",
		`<dt>Third-party notices</dt><dd>In the app's install folder, <span class="mono">THIRD_PARTY_NOTICES</span></dd>`)
}

// Every page carries the policy that blocks scripts and styles from anywhere
// else, and so has none inline; the static files need no session.
func TestConsoleHeadersAndStaticFiles(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	browser := s.start().adminClient(t)

	inline := regexp.MustCompile(`(?i)\sstyle=|\son[a-z]+=|<script>|<style`)
	for _, path := range []string{
		"", "/", "/users", "/users?add=1", "/users?key=alice", "/users?user=alice", "/users?user=alice&remove=alice", "/users?user=alice&revoke=" + key.AccessKey,
		"/spaces", "/spaces?new=1", "/spaces?edit=bucket1-space", "/spaces?remove=bucket1-space",
		"/buckets", "/buckets?new=1", "/buckets?edit=bucket1", "/buckets?remove=bucket1", "/activity", "/backup", "/backup?set=1", "/about",
	} {
		t.Run(strings.ReplaceAll(path, key.AccessKey, "KEY"), func(t *testing.T) {
			browser := browser.in(t)
			resp, body := browser.send(browser.request("GET", path, nil))
			if resp.StatusCode != http.StatusOK {
				t.Errorf("GET %q = %d, want 200", path, resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'self'" {
				t.Errorf("GET %q: Content-Security-Policy = %q", path, got)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("GET %q: Cache-Control = %q, want no-store", path, got)
			}
			if m := inline.FindString(body); m != "" {
				t.Errorf("GET %q has %q, which the policy blocks", path, m)
			}
		})
	}

	stranger := browser
	stranger.sid = ""
	for path, wantType := range map[string]string{"/static/console.css": "text/css", "/static/console.js": "text/javascript", "/static/fonts/InstrumentSans-Variable.woff2": "font/woff2"} {
		t.Run(path, func(t *testing.T) {
			stranger := stranger.in(t)
			resp, _ := stranger.send(stranger.request("GET", path, nil))
			if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) {
				t.Errorf("GET %s = %d %q, want 200 %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), wantType)
			}
		})
	}
}

// With nothing registered, Overview is the first-run checklist, and it shows
// the S3 endpoint at the NAS's address.
func TestConsoleFirstRun(t *testing.T) {
	gw := newSite(t).start()
	_, port, _ := strings.Cut(gw.addr, ":")
	if page := gw.adminClient(t).page("/", "Set up your first bucket", "http://"+lanAddr+":"+port+"<"); strings.Contains(page, `<h2 class="h2">Storage</h2>`) {
		t.Error("the first run shows the storage card")
	}
}

// usageSite has the spaces docs (the share Docs), media (the folder photos in
// the share Media) and gone, whose share is away.
func usageSite(t *testing.T) *site {
	t.Helper()
	s, root := consoleSite(t)
	gone := t.TempDir()
	for _, sp := range []registry.Space{
		{Name: "docs", Path: filepath.Join(root, "Docs")},
		{Name: "media", Path: filepath.Join(root, "Media", "photos")},
		{Name: "gone", Path: gone},
	} {
		if err := s.reg.AddSpace(sp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	return s
}

// S4: Spaces shows what each space's filesystem holds, and nothing for a share that is away.
func TestConsoleSpacesShowUsage(t *testing.T) {
	page := usageSite(t).start().adminClient(t).page("/spaces", `<th class="num">Share used</th>`)

	// The used size, first in the row's one number cell, before what is free.
	used := func(space string) string {
		m := regexp.MustCompile(`edit=` + space + `">` + space + `</a>(?s:.*?)<td class="num">([^<]*)`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no row for the space %s:\n%s", space, page)
		}
		return m[1]
	}
	if docs, gone := used("docs"), used("gone"); !regexp.MustCompile(`^[\d.]+ [KMGTP]?B$`).MatchString(docs) || gone != "" {
		t.Errorf("Used of docs = %q, of gone = %q; want a size and nothing", docs, gone)
	}
}

// A space can be a folder in a share, so the panel says its numbers are the share's.
func TestConsoleSpacePanelSaysUsageIsTheShares(t *testing.T) {
	usageSite(t).start().adminClient(t).page("/spaces?edit=media", "<dt>Share used</dt>", "<dt>Share free</dt>")
}

// S4: Overview's storage card has one row per filesystem, linking to the
// first space on it, with a meter of how full it is; a space whose share is
// away is marked so, without a meter.
func TestConsoleStorageMap(t *testing.T) {
	page := usageSite(t).start().adminClient(t).page("/",
		`<a class="strong" href="`+admin.Path+`/spaces?edit=docs">docs, media</a>`, " free</span><meter ",
		`<a class="strong" href="`+admin.Path+`/spaces?edit=gone">gone</a><span class="badge bad">Share is away</span>`)
	if n := strings.Count(page, `<a class="strong" href=`); n != 2 {
		t.Errorf("the card has %d rows, want 2: docs and media share a filesystem", n)
	}
	if n := strings.Count(page, "<meter "); n != 1 {
		t.Errorf("the card has %d meters, want 1: none for the share that is away", n)
	}
	if !strings.Contains(page, "The folder of the space <strong>gone</strong> cannot be reached.") || strings.Contains(page, "All good") {
		t.Error("Needs attention does not list the space whose share is away, or says that all is good")
	}
}

// A row with a bucket that is not served says how many.
func TestConsoleStorageMapMarksNotServed(t *testing.T) {
	s := newSite(t)
	if err := os.Remove(s.addBucket("bucket1")); err != nil {
		t.Fatal(err)
	}
	s.start().adminClient(t).page("/", `<span class="badge bad">1 bucket is not served</span>`)
}

func TestConsoleRegisterSpace(t *testing.T) {
	s, root := consoleSite(t)
	browser := s.start().adminClient(t)

	browser.page("/spaces?new=1&share=Media", "<option value=\"photos\">photos</option>", "<option value=\"videos\">videos</option>", "QuObjects serves this share")
	browser.done("/spaces", url.Values{"new": {"1"}, "share": {"Media"}, "folder": {"photos"}, "name": {"pics"}, "users": {"alice", "bob"}})
	page := browser.done("/spaces", url.Values{"new": {"1"}, "share": {"Docs"}})
	if !strings.Contains(page, "Space docs registered") {
		t.Error("the result message does not name the space")
	}

	want := []registry.Space{
		{Name: "pics", Path: filepath.Join(root, "Media", "photos"), Users: []string{"alice", "bob"}},
		{Name: "docs", Path: filepath.Join(root, "Docs")},
	}
	if got := browser.state().Spaces; !slices.EqualFunc(got, want, func(a, b registry.Space) bool {
		return a.Name == b.Name && a.Path == b.Path && slices.Equal(a.Users, b.Users)
	}) {
		t.Errorf("spaces = %+v, want %+v", got, want)
	}
}

// A refused form shows its panel again, with the reason, once, and what was entered.
func TestConsoleRegisterSpaceRefused(t *testing.T) {
	s, _ := consoleSite(t)
	browser := s.start().adminClient(t)

	for _, tc := range []struct {
		name   string
		fields url.Values
		want   string
	}{
		{"share another S3 app serves", url.Values{"share": {"Old-S3"}}, "QuObjects serves this share"},
		{"folder out of the share", url.Values{"share": {"Docs"}, "folder": {"../Media"}}, "is not inside the share"},
		{"no share picked", url.Values{}, "Pick a share."},
		{"name that is not one", url.Values{"share": {"Docs"}, "name": {"a/b"}}, "a name is letters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			browser := browser.in(t)
			tc.fields.Set("new", "1")
			status, body, _ := browser.submit("/spaces", tc.fields)
			if status != http.StatusBadRequest || !strings.Contains(body, `<p class="ferr" role="alert">`) || strings.Count(body, `role="alert"`) != 1 || !strings.Contains(body, tc.want) || !strings.Contains(body, "Register space") {
				t.Errorf("%s = %d, want 400 and the panel with %q:\n%s", tc.name, status, tc.want, body)
			}
		})
	}
	_, body, _ := browser.submit("/spaces", url.Values{"new": {"1"}, "share": {"Old-S3"}, "name": {"kept"}, "users": {"bob"}})
	if !strings.Contains(body, `value="kept"`) || !strings.Contains(body, `value="bob" checked`) {
		t.Error("the refused panel does not keep what was entered")
	}
	if spaces := browser.state().Spaces; len(spaces) != 0 {
		t.Errorf("refused forms registered %+v", spaces)
	}
}

func TestConsoleSpaceUsers(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	browser := s.start().adminClient(t)

	page := browser.page("/spaces?edit=bucket1-space", `value="alice" checked`, `value="bob">`)
	if strings.Contains(page, `value="bob" checked`) {
		t.Error("a user who is not on the list is ticked")
	}
	browser.done("/spaces/users", url.Values{"edit": {"bucket1-space"}, "users": {"bob", "carol"}})
	if got := browser.state().Spaces[0].Users; !slices.Equal(got, []string{"bob", "carol"}) {
		t.Errorf("users = %v, want bob and carol", got)
	}
}

// The panel offers only the folders a bucket may have: not one that is
// already a bucket's.
func TestConsoleCreateBucket(t *testing.T) {
	s, root := consoleSite(t)
	if err := s.reg.AddSpace(registry.Space{Name: "media", Path: filepath.Join(root, "Media"), Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.AddBucket(registry.Bucket{Name: "photos", Space: "media", Dir: "photos"}); err != nil {
		t.Fatal(err)
	}
	gw := s.start()
	browser := gw.adminClient(t)

	page := browser.page("/buckets?new=1&space=media", "<option value=\"videos\">videos</option>")
	if strings.Contains(page, "<option value=\"photos\">photos</option>") {
		t.Error("the folder of the bucket photos is offered for a new bucket")
	}
	status, body, _ := browser.submit("/buckets", url.Values{"new": {"1"}, "name": {"Not_A_Name"}, "space": {"media"}, "folder": {"videos"}})
	if status != http.StatusBadRequest || !strings.Contains(body, "not a valid S3 bucket name") || !strings.Contains(body, `value="Not_A_Name"`) {
		t.Errorf("a bad bucket name = %d, want 400 and the panel with the reason and the name", status)
	}
	browser.done("/buckets", url.Values{"new": {"1"}, "name": {"clips"}, "space": {"media"}, "folder": {"videos"}})
	if err := put(t, gw.client(rootAccess, rootSecret), "clips", "object"); err != nil {
		t.Errorf("PutObject into the bucket made in the console: %v", err)
	}
}

// newFolderSite has the spaces docs (the share Docs, with no folder) and media
// (the share Media, with the folders photos and videos). It returns where the shares are.
func newFolderSite(t *testing.T) (*site, string) {
	t.Helper()
	s, root := consoleSite(t)
	for _, sp := range []registry.Space{{Name: "docs", Path: filepath.Join(root, "Docs")}, {Name: "media", Path: filepath.Join(root, "Media")}} {
		if err := s.reg.AddSpace(sp); err != nil {
			t.Fatal(err)
		}
	}
	return s, root
}

// When no folder of the space is free, the panel offers only a new folder, and can be sent.
func TestConsoleCreateBucketWithNoFreeFolderOffersANewOne(t *testing.T) {
	s, _ := newFolderSite(t)
	s.start().adminClient(t).page("/buckets?new=1&space=docs",
		`<option value="/new">A new folder, named after the bucket</option>`, `<button class="btn pri">`, `Create bucket</button>`)
}

// The new-folder choice makes a folder named after the bucket in the space, and serves it.
func TestConsoleCreateBucketInANewFolder(t *testing.T) {
	s, root := newFolderSite(t)
	gw := s.start()
	browser := gw.adminClient(t)

	browser.done("/buckets", url.Values{"new": {"1"}, "name": {"logs"}, "space": {"docs"}, "folder": {"/new"}})
	if info, err := os.Stat(filepath.Join(root, "Docs", "logs")); err != nil || !info.IsDir() {
		t.Fatalf("the folder Docs/logs was not made: %v", err)
	}
	if got := browser.state().Buckets; !slices.Equal(got, []registry.Bucket{{Name: "logs", Space: "docs", Dir: "logs"}}) {
		t.Errorf("buckets = %+v, want logs on the folder logs of docs", got)
	}
	browser.page("/buckets", `buckets?edit=logs">logs</a>`)
	browser.page("/activity", "Bucket logs created, on the folder logs of the space docs")
	if err := put(t, gw.client(rootAccess, rootSecret), "logs", "object"); err != nil {
		t.Errorf("PutObject into the bucket on a new folder: %v", err)
	}
}

// A new folder is refused before anything is made, or removed again when the
// bucket is refused after it was made; what was there stays.
func TestConsoleCreateBucketInANewFolderRefused(t *testing.T) {
	s, root := newFolderSite(t)
	if err := os.WriteFile(filepath.Join(root, "Docs", "notes"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	taken := registry.Bucket{Name: "taken", Space: "media", Dir: "videos"}
	if err := s.reg.AddBucket(taken); err != nil {
		t.Fatal(err)
	}
	browser := s.start().adminClient(t)

	for _, tc := range []struct {
		why, name, space, want string
	}{
		{"a folder of that name is there", "photos", "media", "already in the space media"},
		{"a file of that name is there", "notes", "docs", "already in the space docs"},
		{"the name is not a bucket name", "Not_A_Name", "docs", "not a valid S3 bucket name"},
		{"another bucket has the name", "taken", "docs", "Another bucket has the name taken"},
	} {
		t.Run(tc.why, func(t *testing.T) {
			browser := browser.in(t)
			status, body, _ := browser.submit("/buckets", url.Values{"new": {"1"}, "name": {tc.name}, "space": {tc.space}, "folder": {"/new"}})
			if status != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Errorf("%s = %d, want 400 and %q:\n%s", tc.why, status, tc.want, body)
			}
		})
	}
	if got := browser.state().Buckets; !slices.Equal(got, []registry.Bucket{taken}) {
		t.Errorf("refused forms registered %+v", got)
	}
	for share, want := range map[string][]string{"Docs": {"notes"}, "Media": {"photos", "videos"}} {
		entries, err := os.ReadDir(filepath.Join(root, share))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s holds %v after the refusals, want %v", share, got, want)
		}
	}
}

// Adding a user puts it on the ticked spaces, and can go on to its first key.
func TestConsoleAddUser(t *testing.T) {
	s, _ := newFolderSite(t)
	browser := s.start().adminClient(t)

	browser.page("/users?add=1", `value="carol"`)
	page := browser.done("/users", url.Values{"add": {"1"}, "account": {"carol"}, "spaces": {"docs", "media"}, "firstkey": {"1"}})
	if !strings.Contains(page, "Create key for carol") {
		t.Error("adding with a first key does not lead to the Create key panel")
	}
	for _, sp := range browser.state().Spaces {
		if !slices.Equal(sp.Users, []string{"carol"}) {
			t.Errorf("space %s lists %v, want carol", sp.Name, sp.Users)
		}
	}
	status, body, _ := browser.submit("/users", url.Values{"add": {"1"}, "name": {"ghost"}, "spaces": {"docs"}})
	if status != http.StatusBadRequest || !strings.Contains(body, "No NAS user is named ghost.") || !strings.Contains(body, "Add NAS user") {
		t.Errorf("adding a name that is not on the NAS = %d, want 400 and the panel with the reason", status)
	}
}

// R11: the secret of a new key is in the answer to the form, and nowhere
// after: not in a redirect, not on the page loaded again.
func TestConsoleNewKeySecretShownOnce(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	gw := s.start()
	browser := gw.adminClient(t)

	status, body, location := browser.submit("/keys", url.Values{"key": {"alice"}, "label": {"laptop backups"}})
	if status != http.StatusOK || location != "" {
		t.Fatalf("create key = %d, location %q; want 200 with the key, no redirect", status, location)
	}
	key := s.saved().Keys[0]
	if !strings.Contains(body, key.SecretKey) || !strings.Contains(body, "Save the secret now.") || key.Label != "laptop backups" {
		t.Fatal("the answer does not show the new secret, or the label was not kept")
	}
	if err := put(t, gw.client(key.AccessKey, key.SecretKey), "bucket1", "object"); err != nil {
		t.Errorf("PutObject with the key made in the console: %v", err)
	}
	for _, path := range []string{"/users", "/users?key=alice", "/users?user=alice", "/users?done=key-created&name=alice", "/"} {
		t.Run(path, func(t *testing.T) {
			browser := browser.in(t)
			if page := browser.page(path); strings.Contains(page, key.SecretKey) {
				t.Errorf("GET %s shows the secret again", path)
			}
		})
	}
	browser.page("/users?user=alice", key.AccessKey, "laptop backups")
}

// showSecretSite is a site whose user alice has two keys: one without a label, and "laptop".
func showSecretSite(t *testing.T) (browser adminClient, stateDir string, unlabelled, laptop registry.Key) {
	t.Helper()
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	unlabelled = s.addUser(localUser("alice"))
	laptop, err := s.reg.CreateKey("alice", "laptop", registry.FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	return s.start().adminClient(t), s.stateDir, unlabelled, laptop
}

// showSecret posts Show secret as a key row of alice's panel does, and returns the answer, redirects followed.
func (c adminClient) showSecret(accessKey string) (*http.Response, string) {
	c.t.Helper()
	return c.send(c.form("POST", "/keys/show", url.Values{"show": {accessKey}, "user": {"alice"}}))
}

// Each key row of the user's panel has Show secret, a form that posts the key, not a link.
func TestConsoleUserPanelKeyRowHasShowSecret(t *testing.T) {
	browser, _, _, laptop := showSecretSite(t)
	browser.page("/users?user=alice", `<form method="post" action="`+admin.Path+`/keys/show"><input type="hidden" name="show" value="`+laptop.AccessKey+`"><input type="hidden" name="user" value="alice"><button class="btn sm">Show secret</button></form>`)
}

// The answer to Show secret is the New key panel with that key's secret in its copy field and snippets,
// not stored by the browser, with Done back to the user's panel and no toast.
func TestConsoleShowSecretAnswersWithTheSecret(t *testing.T) {
	browser, _, unlabelled, laptop := showSecretSite(t)

	resp, body := browser.showSecret(laptop.AccessKey)

	if resp.StatusCode != http.StatusOK || resp.Request.Method != "POST" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Show secret = %d after %s, Cache-Control %q; want 200, no redirect, no-store", resp.StatusCode, resp.Request.Method, resp.Header.Get("Cache-Control"))
	}
	for _, want := range []string{panelTitle("Secret of the key &#34;laptop&#34;"), "scrim panel still", `id="secret-key">` + laptop.SecretKey + "<",
		"aws configure set aws_secret_access_key " + laptop.SecretKey + "\n", "secret_access_key = " + laptop.SecretKey + "\n",
		laptop.AccessKey + " " + laptop.SecretKey + " --path on", "AWS_SECRET_ACCESS_KEY=" + laptop.SecretKey,
		`<a class="btn pri" href="` + admin.Path + `/users?user=alice&amp;still=1">Done</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("Show secret: no %q", want)
		}
	}
	if strings.Contains(body, unlabelled.SecretKey) || strings.Contains(body, "done=key-created") {
		t.Error("Show secret shows another key's secret, or says a key was created")
	}
}

// Each Show secret adds one Activity entry that names the key and its user, never the secret.
func TestConsoleShowSecretIsRecordedWithoutTheSecret(t *testing.T) {
	browser, stateDir, _, laptop := showSecretSite(t)
	activity := filepath.Join(stateDir, "activity.jsonl")
	before, err := os.ReadFile(activity)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	browser.showSecret(laptop.AccessKey)

	after, err := os.ReadFile(activity)
	if err != nil {
		t.Fatal(err)
	}
	added := strings.Split(strings.TrimSuffix(strings.TrimPrefix(string(after), string(before)), "\n"), "\n")
	if len(added) != 1 || !strings.Contains(added[0], `Secret of the key \"laptop\" of alice shown.`) || strings.Contains(added[0], laptop.SecretKey) {
		t.Errorf("Show secret added %q to Activity, want one entry that names the key and not its secret", added)
	}
}

// After Show secret, no page that a GET loads shows a secret: not the user's panel, not a URL that names the key.
func TestConsoleShowSecretIsOnNoPageLoadedWithGET(t *testing.T) {
	browser, _, unlabelled, laptop := showSecretSite(t)
	browser.showSecret(laptop.AccessKey)

	for _, path := range []string{"/users", "/users?user=alice", "/users?user=alice&still=1", "/users?show=" + laptop.AccessKey, "/users?user=alice&revoke=" + laptop.AccessKey + "&still=1", "/users?key=alice", "/activity", "/"} {
		t.Run(strings.ReplaceAll(path, laptop.AccessKey, "KEY"), func(t *testing.T) {
			browser := browser.in(t)
			if page := browser.page(path); strings.Contains(page, unlabelled.SecretKey) || strings.Contains(page, laptop.SecretKey) {
				t.Errorf("GET %s shows a secret", path)
			}
		})
	}
}

// Show secret posted from a page on another site is refused, and not recorded as shown.
func TestConsoleShowSecretFromAnotherSiteIsRefused(t *testing.T) {
	browser, _, _, laptop := showSecretSite(t)

	status, body := browser.viaProxy("https://evil.example", "POST", "/keys/show", url.Values{"show": {laptop.AccessKey}, "user": {"alice"}})

	if status != http.StatusForbidden || strings.Contains(body, laptop.SecretKey) {
		t.Errorf("Show secret from another site = %d, want 403 without the secret", status)
	}
	if page := browser.page("/activity"); strings.Contains(page, "Secret of the key") {
		t.Error("a refused Show secret is recorded as shown")
	}
}

// Show secret of a key that is gone says why in the owner's words, at the top of the user's panel.
func TestConsoleShowSecretOfAGoneKeySaysWhy(t *testing.T) {
	browser, _, _, _ := showSecretSite(t)

	status, body, _ := browser.submit("/keys/show", url.Values{"show": {"AKNOTAKEY"}, "user": {"alice"}})

	if status != http.StatusNotFound || !strings.Contains(body, panelTitle("alice")) || !errAtTop("There is no key AKNOTAKEY. It may have been revoked already.").MatchString(body) {
		t.Errorf("Show secret of a key that is gone = %d, want 404 and the reason at the top of the user's panel:\n%s", status, body)
	}
}

// Revoke key, from the user's panel: the confirm shows over the panel, and after the revoke the panel is back with the toast.
func TestConsoleRevokeKey(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	browser := gw.adminClient(t)

	browser.page("/users?user=alice&revoke="+key.AccessKey+"&still=1", panelTitle("alice"), "stops working at once", keepLeadsBackTo("users?user=alice", "Keep key"), `<button class="btn del">Revoke key</button>`)
	page := browser.done("/keys/revoke", url.Values{"revoke": {key.AccessKey}, "user": {"alice"}})
	if !strings.Contains(page, panelTitle("alice")) || !strings.Contains(page, "scrim panel still") || !strings.Contains(page, "Key "+key.AccessKey[:4]+"… revoked.") || strings.Contains(page, key.AccessKey+"</div>") {
		t.Errorf("after Revoke key the user's panel is not back, still, with the toast and without the key:\n%s", page)
	}
	wantCode(t, put(t, gw.client(key.AccessKey, key.SecretKey), "bucket1", "revoked"), "InvalidAccessKeyId")
}

// Removing a user, from its panel, takes it off every space and revokes its keys; the other users keep theirs.
func TestConsoleRemoveUser(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	s.addBucket("bucket2", "alice", "bob")
	s.addUser(localUser("alice"))
	s.addUser(localUser("bob"))
	browser := s.start().adminClient(t)

	browser.page("/users?user=alice&remove=alice&still=1", panelTitle("alice"), "taken off every space", keepLeadsBackTo("users?user=alice", "Keep user"), `<button class="btn del">Remove user</button>`)
	page := browser.done("/users/remove", url.Values{"remove": {"alice"}, "user": {"alice"}})
	if !strings.Contains(page, "User alice removed, and its keys revoked.") || strings.Contains(page, "scrim") {
		t.Errorf("after Remove user the page is not the list with the toast:\n%s", page)
	}
	state := browser.state()
	if len(state.Keys) != 1 || state.Keys[0].User != "bob" || len(state.Spaces[0].Users) != 0 || !slices.Equal(state.Spaces[1].Users, []string{"bob"}) {
		t.Errorf("after removing alice: %+v", state)
	}
}

// A bucket and then its space can be removed; each asks first, and the files stay.
func TestConsoleRemoveBucketAndSpace(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")
	browser := s.start().adminClient(t)

	browser.page("/buckets?remove=bucket1", "Remove the bucket bucket1?", "Keep bucket", `<button class="btn del">Remove bucket</button>`)
	if page := browser.page("/spaces?remove=bucket1-space", "Remove its buckets first"); strings.Contains(page, `class="btn del"`) {
		t.Error("the space can be removed while it has a bucket")
	}
	browser.done("/buckets/remove", url.Values{"remove": {"bucket1"}})
	browser.page("/spaces?remove=bucket1-space", "Keep space", `<button class="btn del">Remove space</button>`)
	browser.done("/spaces/remove", url.Values{"remove": {"bucket1-space"}})
	if state := browser.state(); len(state.Buckets) != 0 || len(state.Spaces) != 0 {
		t.Errorf("after the removals: %+v", state)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Errorf("removing the bucket and its space touched the folder: %v", err)
	}
}

// keepLeadsBackTo is the Keep link of a confirm opened from a panel ("spaces?edit=x"): back to the panel, which does not animate in again.
func keepLeadsBackTo(panel, label string) string {
	return `<a class="btn" href="` + admin.Path + "/" + panel + `&amp;still=1" data-close>` + label + `</a>`
}

// panelTitle is the title of an open panel.
func panelTitle(title string) string { return `<h2 class="h2" id="dlg-title">` + title + `</h2>` }

// The Users list's rows: the name opens the user's panel, and Create key is the one other action.
func TestConsoleUsersRowsOpenThePanelAndCreateKey(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	s.addUser(localUser("alice"))
	page := s.start().adminClient(t).page("/users")

	table := page[strings.Index(page, `id="users-table"`):strings.Index(page, "</table>")]
	links := regexp.MustCompile(`<a [^>]*href="([^"]*)"[^>]*>([^<]*)</a>`).FindAllStringSubmatch(table, -1)
	var got []string
	for _, l := range links {
		got = append(got, l[2]+" "+l[1])
	}
	want := []string{"alice " + admin.Path + "/users?user=alice", "Create key " + admin.Path + "/users?key=alice"}
	if !slices.Equal(got, want) || strings.Contains(table, "<details") || strings.Contains(table, "<button") {
		t.Errorf("the row's actions are %q, want only %q and no expander or button", got, want)
	}
}

// The user's panel: its state and spaces, its keys each with Revoke key, Create key, and Remove user in the danger zone.
func TestConsoleUserPanel(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice", "ghost")
	key := s.addUser(localUser("alice"))
	browser := s.start().adminClient(t)

	browser.page("/users?user=alice", `<div class="scrim panel">`, panelTitle("alice"), `<span class="badge ok">Active</span>`, "NAS user on the space bucket1-space",
		key.AccessKey, `href="`+admin.Path+`/users?user=alice&amp;revoke=`+key.AccessKey+`&amp;still=1">Revoke key</a>`,
		`href="`+admin.Path+`/users?user=alice&amp;key=alice&amp;still=1">Create key</a>`,
		`<div class="dangerzone">`, `href="`+admin.Path+`/users?user=alice&amp;remove=alice&amp;still=1">Remove user</a>`)
	browser.page("/users?user=ghost", panelTitle("ghost"), `<span class="badge bad">Not found on the NAS</span>`, "No keys yet")
}

// Overview's Open for a user not found on the NAS opens that user's panel.
func TestConsoleOverviewOpensTheMissingUsersPanel(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "ghost")
	s.start().adminClient(t).page("/", `href="`+admin.Path+`/users?user=ghost">Open</a>`)
}

// Create key opened from the user's panel takes its place, Cancel goes back to it, and New key's Done lands on it with the toast.
func TestConsoleCreateKeyFromTheUserPanelReturnsToIt(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	browser := s.start().adminClient(t)

	back := admin.Path + "/users?user=alice&amp;still=1"
	browser.page("/users?user=alice&key=alice&still=1", "scrim panel still", "Create key for alice", `<input type="hidden" name="user" value="alice">`, `<a class="btn" href="`+back+`" data-close>Cancel</a>`)
	_, newKey, _ := browser.submit("/keys", url.Values{"key": {"alice"}, "user": {"alice"}, "label": {"laptop"}})
	done := admin.Path + "/users?user=alice&amp;still=1&amp;done=key-created&amp;name=alice"
	if !strings.Contains(newKey, `<a class="btn pri" href="`+done+`">Done, I have saved the secret</a>`) {
		t.Errorf("New key's Done does not lead to the user's panel:\n%s", newKey)
	}
	key := browser.state().Keys[0]
	browser.page("/users?user=alice&still=1&done=key-created&name=alice", panelTitle("alice"), "scrim panel still", key.AccessKey, "Key for alice created.")
}

// Revoke key refused from the user panel: the reason is at the top of the panel when the confirm has nothing left to show.
func TestConsoleRefusedFromTheUserPanelSaysWhyAtTheTop(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	browser := s.start().adminClient(t)

	status, body, _ := browser.submit("/keys/revoke", url.Values{"revoke": {"AKNOTAKEY"}, "user": {"alice"}})
	if status != http.StatusNotFound || !strings.Contains(body, panelTitle("alice")) || !errAtTop("There is no key AKNOTAKEY.").MatchString(body) {
		t.Errorf("refused revoke from the panel = %d, want 404 and the reason at the top of the panel:\n%s", status, body)
	}
}

// A confirm opened from a space's panel shows over that panel, and Keep goes back to the panel.
func TestConsoleSpaceConfirmOpensOverItsPanel(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1")
	browser := s.start().adminClient(t)

	browser.page("/spaces?edit=bucket1-space", `href="`+admin.Path+`/spaces?edit=bucket1-space&amp;remove=bucket1-space&amp;still=1">Remove space</a>`)
	browser.page("/spaces?edit=bucket1-space&remove=bucket1-space", `action="`+admin.Path+`/spaces/users"`, "Remove the space bucket1-space?", keepLeadsBackTo("spaces?edit=bucket1-space", "Keep space"))
}

// A confirm opened from a bucket's panel shows over that panel, and Keep goes back to the panel.
func TestConsoleBucketConfirmOpensOverItsPanel(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1")
	browser := s.start().adminClient(t)

	browser.page("/buckets?edit=bucket1", `href="`+admin.Path+`/buckets?edit=bucket1&amp;remove=bucket1&amp;still=1">Remove bucket</a>`)
	browser.page("/buckets?edit=bucket1&remove=bucket1", "Bucket in the space bucket1-space", "Remove the bucket bucket1?", keepLeadsBackTo("buckets?edit=bucket1", "Keep bucket"))
}

// errAtTop matches a refusal shown first in the body of the open panel or dialog, before any field or banner.
func errAtTop(msg string) *regexp.Regexp {
	return regexp.MustCompile(`<div class="dlg-b">\s*<p class="ferr" role="alert">[^<]*` + regexp.QuoteMeta(msg))
}

// A refused confirm over a panel shows both again, the reason once at the top of the confirm, and the panel as saved.
func TestConsoleRefusedConfirmOverPanelSaysWhyOnce(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	browser := s.start().adminClient(t)

	status, body, _ := browser.submit("/spaces/remove", url.Values{"remove": {"bucket1-space"}, "edit": {"bucket1-space"}})
	if status != http.StatusBadRequest || strings.Count(body, `role="alert"`) != 1 || !errAtTop("still has buckets").MatchString(body) || !strings.Contains(body, "Remove the space bucket1-space?") {
		t.Errorf("refused removal over the panel = %d, want 400 and the reason once, at the top of the confirm:\n%s", status, body)
	}
	if !strings.Contains(body, `value="alice" checked`) || !strings.Contains(body, keepLeadsBackTo("spaces?edit=bucket1-space", "Keep space")) {
		t.Errorf("the panel under the refused confirm is not as saved, or Keep does not lead back to it:\n%s", body)
	}
}

func TestConsoleRefusedPanelSaysWhyAtTheTop(t *testing.T) {
	s, _ := consoleSite(t)
	_, body, _ := s.start().adminClient(t).submit("/spaces", url.Values{"new": {"1"}})
	if !errAtTop("Pick a share.").MatchString(body) {
		t.Errorf("the refusal is not at the top of the panel's body:\n%s", body)
	}
}

func TestConsoleRefusedCreateBucketSaysWhyAtTheTop(t *testing.T) {
	s, _ := newFolderSite(t)
	_, body, _ := s.start().adminClient(t).submit("/buckets", url.Values{"new": {"1"}, "name": {"Not_A_Name"}, "space": {"docs"}, "folder": {"/new"}})
	if !errAtTop("not a valid S3 bucket name").MatchString(body) {
		t.Errorf("the refusal is not at the top of the Create bucket panel's body:\n%s", body)
	}
}

// scrimOpen is the start of a container over the page: a panel (`scrim panel`) or a centered dialog (`scrim`).
var scrimOpen = regexp.MustCompile(`<div class="(scrim[^"]*)">`)

// containers splits a page into its containers, each keyed by its class, from its start to the next one or the page's end.
func containers(body string) (classes, texts []string) {
	starts := scrimOpen.FindAllStringSubmatchIndex(body, -1)
	for i, m := range starts {
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		classes, texts = append(classes, body[m[2]:m[3]]), append(texts, body[m[0]:end])
	}
	return classes, texts
}

// The container rule: a centered dialog holds no field. Fields are in panels; a dialog is a yes or no.
func TestConsoleNoDialogHoldsAField(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice", "ghost")
	key := s.addUser(localUser("alice"))
	backupOn(t, s, "/nowhere")
	browser := s.start().adminClient(t)

	pages := browser.collect([]string{
		"/backup?set=1", "/backup?set=1&off=1",
		"/users?add=1", "/users?key=alice", "/users?user=alice", "/users?user=alice&remove=alice", "/users?user=alice&revoke=" + key.AccessKey,
		"/spaces?new=1", "/spaces?edit=bucket1-space", "/spaces?remove=bucket1-space", "/spaces?edit=bucket1-space&remove=bucket1-space",
		"/buckets?new=1", "/buckets?edit=bucket1", "/buckets?remove=bucket1", "/buckets?edit=bucket1&remove=bucket1",
	}, []formPost{
		{"/keys", url.Values{"key": {"alice"}}},
		{"/keys", url.Values{"key": {"ghost"}}},
		{"/buckets", url.Values{"new": {"1"}, "name": {"Not_A_Name"}, "space": {"bucket1-space"}}},
		{"/users", url.Values{"add": {"1"}}},
		{"/spaces", url.Values{"new": {"1"}}},
		{"/backup", url.Values{"set": {"1"}}},
	})
	field := regexp.MustCompile(`<select|<textarea|<input\b[^>]*>`)
	for name, body := range pages {
		classes, texts := containers(body)
		for i, class := range classes {
			if class == "scrim" && slices.ContainsFunc(field.FindAllString(texts[i], -1), func(f string) bool { return !strings.Contains(f, `type="hidden"`) }) {
				t.Errorf("%s: a centered dialog holds a field:\n%s", name, texts[i])
			}
		}
	}
}

// Create key, New key and Create bucket are panels. New key and a refused form replace the panel
// they were posted from, so they do not animate in again.
func TestConsoleFormsArePanels(t *testing.T) {
	s, root := consoleSite(t)
	s.addBucket("bucket1", "alice", "ghost")
	if err := s.reg.AddSpace(registry.Space{Name: "two", Path: filepath.Join(root, "Media")}); err != nil {
		t.Fatal(err)
	}
	browser := s.start().adminClient(t)

	_, newKey, _ := browser.submit("/keys", url.Values{"key": {"alice"}})
	_, refusedKey, _ := browser.submit("/keys", url.Values{"key": {"ghost"}})
	_, refusedBucket, _ := browser.submit("/buckets", url.Values{"new": {"1"}, "name": {"Not_A_Name"}, "space": {"bucket1-space"}})
	firstKey := browser.done("/users", url.Values{"add": {"1"}, "account": {"carol"}, "spaces": {"two"}, "firstkey": {"1"}})
	_, refusedBackup, _ := browser.submit("/backup", url.Values{"set": {"1"}})
	for _, tc := range []struct {
		name, body, title, want string
	}{
		{"Create key", browser.page("/users?key=alice"), "Create key for alice", "scrim panel"},
		{"Create bucket", browser.page("/buckets?new=1"), "Create bucket", "scrim panel"},
		{"New key", newKey, "New key for alice", "scrim panel still"},
		{"refused Create key", refusedKey, "Create key for ghost", "scrim panel still"},
		{"refused Create bucket", refusedBucket, "Create bucket", "scrim panel still"},
		{"first key after Add NAS user", firstKey, "Create key for carol", "scrim panel still"},
		{"Set up backup", browser.page("/backup?set=1"), "Set up backup", "scrim panel"},
		{"refused Set up backup", refusedBackup, "Set up backup", "scrim panel still"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			classes, texts := containers(tc.body)
			if i := slices.IndexFunc(texts, func(text string) bool { return strings.Contains(text, tc.title) }); i < 0 || classes[i] != tc.want {
				t.Errorf("%s: %q is not in a %q container:\n%s", tc.name, tc.title, tc.want, tc.body)
			}
		})
	}
}

// A refused key shows its reason under its field, in the panel it was posted from.
func TestConsoleRefusedKeySaysWhyUnderItsField(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "ghost")
	_, body, _ := s.start().adminClient(t).submit("/keys", url.Values{"key": {"ghost"}, "label": {"ci"}})
	underField := regexp.MustCompile(`id="label-hint">[^<]*</span>\s*<p class="ferr" role="alert">No NAS user is named ghost\. Check the name, or make the account in the QTS Control Panel first\.</p>`)
	if !underField.MatchString(body) || strings.Count(body, `role="alert"`) != 1 || !strings.Contains(body, `value="ci"`) {
		t.Errorf("the refused key does not say why once, under its field, with the label kept:\n%s", body)
	}
}

// The keyboard starts in the open form: its first field, and only it, has autofocus.
func TestConsoleFormPanelFocusesItsFirstField(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "alice")
	key, err := s.reg.CreateKey("alice", "", registry.Access{Buckets: map[string]registry.Level{"bucket1": registry.ReadWrite}})
	if err != nil {
		t.Fatal(err)
	}
	browser := s.start().adminClient(t)

	autofocused := regexp.MustCompile(`<[a-z]+\b[^>]*\bautofocus\b[^>]*>`)
	for path, first := range map[string]string{
		"/users?add=1":     `data-filter="accounts"`,
		"/users?key=alice": `id="label"`,
		"/spaces?new=1":    `id="name"`,
		"/buckets?new=1":   `id="name"`,
		"/backup?set=1":    `id="password"`,
		"/users?user=alice&access=" + key.AccessKey: `value="some" checked`,
	} {
		t.Run(path, func(t *testing.T) {
			browser := browser.in(t)
			if got := autofocused.FindAllString(browser.page(path), -1); len(got) != 1 || !strings.Contains(got[0], first) {
				t.Errorf("GET %s: autofocus is on %q, want only the first field (%s)", path, got, first)
			}
		})
	}
}

// A bucket that is not served shows why, on Overview and Buckets, and Retry
// serves it once the cause is gone. Meanwhile it does not fail other changes:
// a key made then still shows its secret.
func TestConsoleNotServedBucket(t *testing.T) {
	s, _ := consoleSite(t)
	folder := s.addBucket("bucket1", "alice")
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	gw := s.start()
	browser := gw.adminClient(t)

	browser.page("/", `<span class="badge bad">Not served</span>`, "<strong>bucket1</strong> is not served", "/folder is missing", `<button class="btn sm">Retry</button>`, "0 of 1 buckets served")
	browser.page("/buckets", `<span class="badge bad">Not served</span>`, "/folder is missing")
	if status, body, _ := browser.submit("/keys", url.Values{"key": {"alice"}}); status != http.StatusOK || !strings.Contains(body, "New key for alice") {
		t.Errorf("create key while a bucket is not served = %d, want 200 with the new key:\n%s", status, body)
	}
	if page := browser.done("/buckets/retry", nil); !strings.Contains(page, "still not served") {
		t.Errorf("Retry while the folder is missing does not say so:\n%s", page)
	}
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	page := browser.done("/buckets/retry", nil)
	if !strings.Contains(page, "every bucket is served") || !strings.Contains(page, `<span class="badge ok">Served</span>`) {
		t.Errorf("after Retry the page does not show the bucket served:\n%s", page)
	}
	if err := put(t, gw.client(rootAccess, rootSecret), "bucket1", "object"); err != nil {
		t.Errorf("PutObject after Retry: %v", err)
	}
}

// failingRetry is a console with bucket1 not served, so Retry is offered, and
// bucket2 served until its folder goes away: the retry's apply then fails.
func failingRetry(t *testing.T) adminClient {
	t.Helper()
	s, _ := consoleSite(t)
	if err := os.Remove(s.addBucket("bucket1")); err != nil {
		t.Fatal(err)
	}
	folder := s.addBucket("bucket2", "alice")
	browser := s.start().adminClient(t)
	if err := os.Rename(folder, folder+".away"); err != nil {
		t.Fatal(err)
	}
	return browser
}

// The error of a failed apply, in plain words, in the page banner or at the top of the open panel's body.
var (
	retryErrInBanner = regexp.MustCompile(`<p class="banner bad" role="alert">[^<]*bucket bucket2 is not served: its folder [^<]*/folder is missing\.`)
	retryErrInPanel  = regexp.MustCompile(`<div class="dlg-b">\s*<p class="ferr" role="alert">[^<]*bucket bucket2 is not served: its folder [^<]*/folder is missing\.`)
)

func TestConsoleFailedRetryFromOverviewSaysWhy(t *testing.T) {
	status, body, _ := failingRetry(t).submit("/retry", nil)
	if status != http.StatusInternalServerError || !retryErrInBanner.MatchString(body) {
		t.Errorf("failed Retry on Overview = %d, want 500 and the error in the page banner:\n%s", status, body)
	}
}

func TestConsoleFailedRetryFromBucketsListSaysWhy(t *testing.T) {
	status, body, _ := failingRetry(t).submit("/buckets/retry", nil)
	if status != http.StatusInternalServerError || !retryErrInBanner.MatchString(body) {
		t.Errorf("failed Retry on the Buckets list = %d, want 500 and the error in the page banner:\n%s", status, body)
	}
}

func TestConsoleFailedRetryFromBucketPanelSaysWhy(t *testing.T) {
	status, body, _ := failingRetry(t).submit("/buckets/retry", url.Values{"edit": {"bucket1"}})
	if status != http.StatusInternalServerError || !retryErrInPanel.MatchString(body) || strings.Count(body, `role="alert"`) != 1 {
		t.Errorf("failed Retry in the bucket panel = %d, want 500 and the error once, at the top of the panel:\n%s", status, body)
	}
}

// The panel covers the page and its banner, so it has to say itself that the new key is not in effect yet.
func TestConsoleNewKeySavedButNotInEffectSaysWhy(t *testing.T) {
	status, body, _ := failingRetry(t).submit("/keys", url.Values{"key": {"alice"}})
	if status != http.StatusOK || !strings.Contains(body, "New key for alice") {
		t.Fatalf("Create key = %d, want 200 with the new key:\n%s", status, body)
	}
	if !retryErrInPanel.MatchString(body) || strings.Count(body, `role="alert"`) != 1 {
		t.Errorf("the error is not there once, at the top of the New key panel:\n%s", body)
	}
}

// Spaces says of each space whether its buckets are served.
func TestConsoleSpacesShowWhetherTheirBucketsAreServed(t *testing.T) {
	page := failingRetry(t).page("/spaces")
	chip := func(space string) string {
		m := regexp.MustCompile(`edit=` + space + `">` + space + `</a>(?s:.*?)<span class="badge[^"]*">(\d+ (?:not )?served|No buckets)</span>`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no row for the space %s:\n%s", space, page)
		}
		return m[1]
	}
	if missing, there := chip("bucket1-space"), chip("bucket2-space"); missing != "1 not served" || there != "1 served" {
		t.Errorf("chips = %q and %q, want %q and %q", missing, there, "1 not served", "1 served")
	}
}

func TestConsoleMarksUserNotOnTheNAS(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "ghost")
	browser := s.start().adminClient(t)

	browser.page("/users", "Not found on the NAS")
	browser.page("/", "<strong>ghost</strong> is not found on the NAS")
}

// A space on a share that NFS clients can write carries a warning.
func TestConsoleNFSWarning(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")
	share, err := filepath.EvalSymlinks(filepath.Dir(folder))
	if err != nil {
		t.Fatal(err)
	}
	browser := s.start().adminClient(t)
	if strings.Contains(browser.page("/spaces"), "Writable over NFS") {
		t.Error("a share that is not exported carries the NFS warning")
	}
	s.nas.NFS = []string{share}
	browser.page("/spaces", "Writable over NFS")
	browser.page("/", "is writable over NFS")
}

// oldWords are words the console must not use, per the vocabulary table in docs/console-design.md. A refusal
// starts with a capital, as a sentence to the owner does, not with a program's "verb "name":".
var oldWords = regexp.MustCompile(`Retry now|>Serving<|Not serving|Show space|Show user|>Edit<|badge off|>Warning<|Register a space<|Create a bucket<|Create a key<|Create a key for [^<]*</h2>|Remove user and revoke keys|>Add user<|Save changes|Tried again|Nothing has happened yet\.</h2>|users\?remove=[^"]*">Remove<|users\?revoke=[^"]*">Revoke<|role="alert">[^A-Z]`)

// Every page, panel, confirm, toast and refused form of the console speaks the vocabulary table.
func TestConsoleSpeaksOneVocabulary(t *testing.T) {
	s, _ := consoleSite(t)
	share := filepath.Dir(s.addBucket("bucket1", "alice", "ghost"))
	if err := os.Remove(s.addBucket("bucket2", "alice")); err != nil {
		t.Fatal(err)
	}
	key := s.addUser(localUser("alice"))
	s.nas.NFS = []string{share}
	backupOn(t, s, "/nowhere")
	browser := s.start().adminClient(t)

	pages := browser.collect([]string{
		"/", "/?done=retried", "/?done=still-closed", "/about", "/activity",
		"/users", "/users?add=1", "/users?key=alice", "/users?user=alice", "/users?user=ghost", "/users?user=alice&key=alice&still=1", "/users?user=alice&remove=alice", "/users?user=alice&revoke=" + key.AccessKey,
		"/users?done=user-added&name=carol", "/users?done=user-removed&name=carol", "/users?done=key-created&name=alice", "/users?done=key-revoked&name=x",
		"/spaces", "/spaces?new=1", "/spaces?edit=bucket1-space", "/spaces?edit=bucket1-space&remove=bucket1-space",
		"/spaces?done=space-registered&name=x", "/spaces?done=space-saved&name=x", "/spaces?done=space-removed&name=x",
		"/buckets", "/buckets?new=1", "/buckets?edit=bucket1", "/buckets?edit=bucket2", "/buckets?edit=bucket1&remove=bucket1",
		"/buckets?done=bucket-created&name=x", "/buckets?done=bucket-removed&name=x",
		"/backup", "/backup?set=1", "/backup?set=1&off=1&still=1", "/backup?done=backup-set", "/backup?done=backup-saved", "/backup?done=backup-off",
	}, []formPost{
		{"/spaces", url.Values{"new": {"1"}}},
		{"/spaces", url.Values{"new": {"1"}, "share": {"Docs"}, "name": {"bucket1-space"}}},
		{"/spaces/remove", url.Values{"remove": {"bucket1-space"}, "edit": {"bucket1-space"}}},
		{"/buckets", url.Values{"new": {"1"}, "name": {"bucket1"}, "space": {"bucket1-space"}, "folder": {"/new"}}},
		{"/buckets/remove", url.Values{"remove": {"gone"}}},
		{"/users", url.Values{"add": {"1"}, "name": {"nobody"}, "spaces": {"bucket1-space"}}},
		{"/keys", url.Values{"key": {"ghost"}}},
		{"/keys/revoke", url.Values{"revoke": {"AKNOTAKEY"}}},
		{"/keys/revoke", url.Values{"revoke": {"AKNOTAKEY"}, "user": {"alice"}}},
		{"/backup", url.Values{"set": {"1"}}},
		{"/backup", url.Values{"set": {"1"}, "password": {"short"}, "confirm": {"short"}}},
	})
	for name, body := range pages {
		if old := oldWords.FindAllString(body, -1); old != nil {
			t.Errorf("%s still says %q", name, old)
		}
	}
}

// With nothing registered, the first-run checklist and the empty Activity speak the vocabulary too.
func TestConsoleFirstRunSpeaksOneVocabulary(t *testing.T) {
	browser := newSite(t).start().adminClient(t)
	for _, path := range []string{"/", "/activity", "/backup"} {
		t.Run(path, func(t *testing.T) {
			browser := browser.in(t)
			if old := oldWords.FindAllString(browser.page(path), -1); old != nil {
				t.Errorf("GET %s still says %q", path, old)
			}
		})
	}
}

// A refusal says what is wrong and what to do, in the owner's words.
func TestConsoleRefusalsSayWhatToDo(t *testing.T) {
	s, _ := newFolderSite(t)
	s.addBucket("bucket1")
	browser := s.start().adminClient(t)

	for _, tc := range []struct {
		why    string
		path   string
		fields url.Values
		want   string
	}{
		{"space with buckets", "/spaces/remove", url.Values{"remove": {"bucket1-space"}}, "The space bucket1-space still has buckets."},
		{"user not on the NAS", "/users", url.Values{"add": {"1"}, "name": {"nobody"}, "spaces": {"docs"}}, "No NAS user is named nobody. Check the name, or make the account in the QTS Control Panel first."},
		{"name of another bucket", "/buckets", url.Values{"new": {"1"}, "name": {"bucket1"}, "space": {"docs"}, "folder": {"/new"}}, "Another bucket has the name bucket1. Pick another name."},
		{"bucket already removed", "/buckets/remove", url.Values{"remove": {"gone"}}, "There is no bucket named gone. It may have been removed already."},
	} {
		t.Run(tc.why, func(t *testing.T) {
			browser := browser.in(t)
			if _, body, _ := browser.submit(tc.path, tc.fields); !strings.Contains(body, `role="alert">`+tc.want) {
				t.Errorf("%s: the refusal does not say %q:\n%s", tc.why, tc.want, body)
			}
		})
	}
}

// A page on another site cannot post the console's forms with the administrator's session.
func TestConsoleRefusesCrossOriginForms(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1")
	browser := s.start().adminClient(t)

	req := browser.form("POST", "/buckets/remove", url.Values{"remove": {"bucket1"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if resp, _ := browser.send(req); resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site form post = %d, want 403", resp.StatusCode)
	}
	if len(browser.state().Buckets) != 1 {
		t.Error("the cross-site form removed the bucket")
	}
}
