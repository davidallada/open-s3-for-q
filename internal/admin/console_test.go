package admin

import (
	"context"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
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
		t.Run(fmt.Sprint(args...), func(t *testing.T) {
			if got, err := dict(args...); err == nil {
				t.Errorf("dict(%v) = %v, want an error", args, got)
			}
		})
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
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			if got := size(n); got != want {
				t.Errorf("size(%d) = %q, want %q", n, got, want)
			}
		})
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
		t.Run(p.Path, func(t *testing.T) {
			if rec := call(t, h, "GET", p.Path, "", nil); rec.Code != http.StatusOK {
				t.Errorf("GET %s with a bucket whose space is missing = %d, want 200", p.Path, rec.Code)
			}
		})
	}
	for path, want := range map[string]string{
		"/buckets":                  `buckets?edit=orphan">orphan</a>`,
		"/buckets?edit=orphan":      "Bucket in the space gone",
		"/buckets?new=1&space=here": ">f</option>",
		"/backup?set=1":             ">Share/f</option>",
	} {
		t.Run(path, func(t *testing.T) {
			if rec := call(t, h, "GET", path, "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("GET %s with a bucket whose space is missing = %d, want 200 and %q:\n%s", path, rec.Code, want, rec.Body)
			}
		})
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

// saves counts how often the registry in stateDir is saved while f runs: each save starts with a new temp file.
func saves(t *testing.T, stateDir string, f func()) int {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.InotifyAddWatch(fd, stateDir, syscall.IN_CREATE); err != nil {
		t.Fatal(err)
	}
	f()
	events := make([]byte, 64<<10)
	n, err := syscall.Read(fd, events)
	if err != nil && !errors.Is(err, syscall.EAGAIN) { // EAGAIN: nothing was made
		t.Fatal(err)
	}
	return strings.Count(string(events[:max(n, 0)]), "registry.json.tmp-")
}

// Add NAS user puts the user on all the ticked spaces in one save, so none is saved without the others,
// and Activity names only the spaces the user was not on before.
func TestConsoleAddUserToSpacesIsOneSave(t *testing.T) {
	nas := &platform.Fake{AdminSessions: []string{adminSID}}
	nas.SetUser(platform.User{Name: "alice"})
	stateDir := t.TempDir()
	h, reg, history := testServerOn(t, nas, stateDir, func() error { return nil })
	for _, name := range []string{"a", "b", "c"} {
		if err := reg.AddSpace(registry.Space{Name: name, Path: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		spaces         []string
		want, activity string
	}{
		{[]string{"a"}, "a", "User alice added to the space a."},
		{[]string{"a", "b", "c"}, "a b c", "User alice added to the spaces b, c."},
		{[]string{"a", "b"}, "a b c", "User alice saved, with no change."},
	} {
		n := saves(t, stateDir, func() {
			fields := url.Values{"add": {"1"}, "name": {"alice"}, "spaces": tc.spaces}
			if rec := call(t, h, "POST", "/users", form, strings.NewReader(fields.Encode())); rec.Code != http.StatusSeeOther {
				t.Fatalf("adding alice to %v = %d, want 303:\n%s", tc.spaces, rec.Code, rec.Body)
			}
		})
		var on []string
		for _, sp := range reg.State().Spaces {
			if slices.Equal(sp.Users, []string{"alice"}) {
				on = append(on, sp.Name)
			}
		}
		if got := strings.Join(on, " "); n > 1 || got != tc.want {
			t.Errorf("adding alice to %v took %d saves and leaves alice on %q; want at most one save and %q", tc.spaces, n, got, tc.want)
		}
		if got := history.List()[0].Text; got != tc.activity {
			t.Errorf("adding alice to %v is in Activity as %q, want %q", tc.spaces, got, tc.activity)
		}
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
		t.Run(tc.why, func(t *testing.T) {
			method := "GET"
			if tc.body != "" {
				method = "POST"
			}
			if body := call(t, h, method, tc.path, tc.contentType, strings.NewReader(tc.body)).Body.String(); !alert.MatchString(body) {
				t.Errorf("%s: no error is a sentence:\n%s", tc.why, body)
			}
		})
	}
	req := httptest.NewRequest("GET", Path+"/api/v1/state", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if want := `{"error":"Log in to the NAS as an administrator first."}`; strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("the API without a session answers %s, want %s", rec.Body, want)
	}
}

// failingLists is a NAS that cannot list its shares, or its accounts, as when getent fails.
type failingLists struct {
	*platform.Fake
	shares, accounts error
}

func (n failingLists) Shares(context.Context) ([]platform.Share, error) { return nil, n.shares }
func (n failingLists) Accounts(context.Context) ([]string, error)       { return nil, n.accounts }

// When the NAS cannot list its shares or accounts, every form that offers or checks them says so in a sentence.
func TestFailedListsAreSentences(t *testing.T) {
	failed := errors.New(`getent group "everyone": exit status 1`)
	for _, tc := range []struct {
		what           string
		nas            failingLists
		opened, posted []string
	}{
		{"shares", failingLists{shares: failed}, []string{"/spaces?new=1", "/backup?set=1"}, []string{"/spaces", "/backup"}},
		{"user accounts", failingLists{accounts: failed}, []string{"/spaces?new=1", "/spaces?edit=here", "/users?add=1"}, nil},
	} {
		t.Run(tc.what, func(t *testing.T) {
			tc.nas.Fake = &platform.Fake{AdminSessions: []string{adminSID}}
			h, reg, _ := testServerOn(t, tc.nas, t.TempDir(), func() error { return nil })
			if err := reg.AddSpace(registry.Space{Name: "here", Path: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			want := `role="alert">The NAS could not list its ` + tc.what + ": " + html.EscapeString(failed.Error()) + ". Try again.<"
			for _, path := range tc.opened {
				if rec := call(t, h, "GET", path, "", nil); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), want) {
					t.Errorf("GET %s = %d, want 500 and %q:\n%s", path, rec.Code, want, rec.Body)
				}
			}
			for _, path := range tc.posted {
				fields := url.Values{"share": {"Docs"}, "folder": {"Docs"}, "password": {"a long password"}, "confirm": {"a long password"}, "keep": {"30"}}
				if rec := call(t, h, "POST", path, form, strings.NewReader(fields.Encode())); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), want) {
					t.Errorf("POST %s = %d, want 500 and %q:\n%s", path, rec.Code, want, rec.Body)
				}
			}
		})
	}
}

func TestConsoleFormOverTheCapIsTooLarge(t *testing.T) {
	h, _, _ := testServer(t, func() error { return nil })
	rec := call(t, h, "POST", "/users", form, strings.NewReader("name="+strings.Repeat("x", 1<<20)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /users with a form over 1 MiB = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

// backupForm is a server with a backup into folder, below the share Vault, beside the share Apps.
func backupForm(t *testing.T, folder string) (http.Handler, *registry.Registry, *activity.Log, *platform.Fake, string) {
	t.Helper()
	root := t.TempDir()
	apps, vault := filepath.Join(root, "Apps"), filepath.Join(root, "Vault")
	for _, dir := range []string{apps, filepath.Join(vault, folder)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	nas := &platform.Fake{AdminSessions: []string{adminSID}, ShareList: []platform.Share{{Name: "Apps", Path: apps}, {Name: "Vault", Path: vault}}}
	h, reg, history := testServerOn(t, nas, t.TempDir(), func() error { return nil })
	if err := reg.SetBackup(registry.Backup{Folder: filepath.Join(vault, folder), Password: "a test passphrase", Keep: 30}); err != nil {
		t.Fatal(err)
	}
	return h, reg, history, nas, vault
}

// folderField is the Folder field of the backup form in body: its options, and the error under it.
func folderField(t *testing.T, body string) (options []string, refusal string) {
	t.Helper()
	_, field, ok := strings.Cut(body, `for="folder">Folder</label>`)
	field, _, ok2 := strings.Cut(field, `for="keep"`)
	if !ok || !ok2 {
		t.Fatalf("no Folder field in:\n%s", body)
	}
	options = regexp.MustCompile(`<option[^>]*>[^<]*</option>`).FindAllString(field, -1)
	if m := regexp.MustCompile(`role="alert">([^<]*)<`).FindStringSubmatch(field); m != nil {
		refusal = html.UnescapeString(m[1])
	}
	return options, refusal
}

func saveBackup(t *testing.T, h http.Handler, folder string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, h, "POST", "/backup", form, strings.NewReader(url.Values{"set": {"1"}, "folder": {folder}, "keep": {"60"}}.Encode()))
}

// The saved folder is in the list and selected even when it cannot take a backup now: with nothing
// selected the browser sends the first folder, and the backup moves there unseen. Saving with it
// still selected changes nothing; another folder can be picked.
func TestConsoleChangeBackupWhileItsFolderIsMissing(t *testing.T) {
	for name, tc := range map[string]struct {
		gone    func(t *testing.T, reg *registry.Registry, nas *platform.Fake, vault string)
		value   func(vault string) string // of the saved folder's option
		refusal string
	}{
		"the NAS has no such share": {
			gone: func(_ *testing.T, _ *registry.Registry, nas *platform.Fake, _ string) {
				nas.ShareList = nas.ShareList[:1]
			},
			value:   func(vault string) string { return filepath.Join(vault, "bk") },
			refusal: "is not there now: the NAS has no share that holds it.",
		},
		"the share cannot be read": {
			gone: func(t *testing.T, _ *registry.Registry, _ *platform.Fake, vault string) {
				if os.Geteuid() == 0 {
					t.Skip("root reads a folder whatever its mode")
				}
				// Search but not read: the folder in it is still found, the share cannot be listed.
				if err := os.Chmod(vault, 0o100); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(vault, 0o700) })
			},
			refusal: "is not there now: its share cannot be read:",
		},
		"the folder was renamed": {
			gone: func(t *testing.T, _ *registry.Registry, _ *platform.Fake, vault string) {
				if err := os.Rename(filepath.Join(vault, "bk"), filepath.Join(vault, "old")); err != nil {
					t.Fatal(err)
				}
			},
			refusal: "does not exist.",
		},
		"a bucket is on the folder": {
			gone: func(t *testing.T, reg *registry.Registry, _ *platform.Fake, vault string) {
				if err := reg.AddSpace(registry.Space{Name: "v", Path: vault}); err != nil {
					t.Fatal(err)
				}
				if err := reg.AddBucket(registry.Bucket{Name: "bkt", Space: "v", Dir: "bk"}); err != nil {
					t.Fatal(err)
				}
			},
			refusal: "is in the folder of the bucket bkt",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, reg, history, nas, vault := backupForm(t, "bk")
			value := "Vault/bk"
			if tc.value != nil {
				value = tc.value(vault)
			}
			saved := *reg.State().Backup
			tc.gone(t, reg, nas, vault)
			want := `<option value="` + value + `" selected>` + value + ` (not there now)</option>`

			options, _ := folderField(t, call(t, h, "GET", "/backup?set=1", "", nil).Body.String())
			if !slices.Contains(options, want) || strings.Count(strings.Join(options, ""), " selected>") != 1 {
				t.Errorf("Change backup offers %q, want %q as the one selected", options, want)
			}

			rec := saveBackup(t, h, value)
			options, refusal := folderField(t, rec.Body.String())
			if rec.Code != http.StatusBadRequest || !strings.Contains(refusal, tc.refusal) {
				t.Errorf("Save backup = %d, under Folder %q; want 400 and %q", rec.Code, refusal, tc.refusal)
			}
			if !slices.Contains(options, want) {
				t.Errorf("the refused form offers %q, want %q", options, want)
			}
			if got := *reg.State().Backup; got != saved || len(history.List()) != 0 {
				t.Errorf("after the refusal the backup is into %s keeping %d, %d Activity entries; want no change", got.Folder, got.Keep, len(history.List()))
			}

			if rec := saveBackup(t, h, "Apps"); rec.Code != http.StatusSeeOther || reg.State().Backup.Folder == saved.Folder {
				t.Errorf("Save backup into Apps = %d, backup into %s; want 303 and the move", rec.Code, reg.State().Backup.Folder)
			}
		})
	}
}

// The saved password stays only when both fields are empty. One typed in Password again alone is not
// ignored: the form is refused under that field, and nothing is saved.
func TestConsoleChangeBackupWithOnlyPasswordAgain(t *testing.T) {
	h, reg, history, _, _ := backupForm(t, "bk")
	saved := *reg.State().Backup
	fields := url.Values{"set": {"1"}, "folder": {"Vault/bk"}, "keep": {"60"}, "password": {""}, "confirm": {"another passphrase"}}
	rec := call(t, h, "POST", "/backup", form, strings.NewReader(fields.Encode()))
	underField := regexp.MustCompile(`id="confirm"[^>]*>\s*<p class="ferr" role="alert">The two passwords differ\. Type the same password in both\.<`)
	if rec.Code != http.StatusBadRequest || !underField.MatchString(rec.Body.String()) {
		t.Errorf("Save backup with only Password again = %d, want 400 and why under that field:\n%s", rec.Code, rec.Body)
	}
	if *reg.State().Backup != saved || len(history.List()) != 0 {
		t.Errorf("the refused form saved a change, with %d Activity entries", len(history.List()))
	}
}

// A saved folder below a share's top is not among those offered, and is still the one selected.
func TestConsoleChangeBackupBelowASharesTop(t *testing.T) {
	h, reg, _, _, _ := backupForm(t, "a/b")
	saved := reg.State().Backup.Folder
	options, _ := folderField(t, call(t, h, "GET", "/backup?set=1", "", nil).Body.String())
	if want := `<option value="Vault/a/b" selected>Vault/a/b</option>`; !slices.Contains(options, want) {
		t.Errorf("Change backup offers %q, want %q", options, want)
	}
	if rec := saveBackup(t, h, "Vault/a/b"); rec.Code != http.StatusSeeOther || reg.State().Backup.Folder != saved || reg.State().Backup.Keep != 60 {
		t.Errorf("Save backup = %d, backup into %s keeping %d; want 303, %s and 60", rec.Code, reg.State().Backup.Folder, reg.State().Backup.Keep, saved)
	}
}

// A share that goes away while the form is open: the refused form keeps the folder that was picked.
func TestConsoleChangeBackupShareGoneWhileTheFormIsOpen(t *testing.T) {
	h, reg, _, nas, _ := backupForm(t, "bk")
	saved := *reg.State().Backup
	nas.ShareList = nas.ShareList[:1]
	rec := saveBackup(t, h, "Vault/bk")
	options, refusal := folderField(t, rec.Body.String())
	if want := "The folder Vault/bk is not there now: the NAS has no share that holds it. Pick another folder, or bring its share back."; rec.Code != http.StatusBadRequest || refusal != want {
		t.Errorf("Save backup = %d, under Folder %q; want 400 and %q", rec.Code, refusal, want)
	}
	if want := `<option value="Vault/bk" selected>Vault/bk (not there now)</option>`; !slices.Contains(options, want) || *reg.State().Backup != saved {
		t.Errorf("the refused form offers %q, want %q and the backup unchanged", options, want)
	}
}

// A key's Created date is in local time, as its Last used is: in UTC, a key made and used on one evening
// looks used the day before it was made.
func TestConsoleKeyCreatedIsInLocalTime(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC-5", -5*60*60)
	t.Cleanup(func() { time.Local = old })
	stateDir := t.TempDir()
	const registryJSON = `{"keys":{"AKTEST":{"access_key":"AKTEST","user":"alice","created":"2026-12-21T02:00:00Z","access":{}}}}`
	if err := os.WriteFile(filepath.Join(stateDir, "registry.json"), []byte(registryJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	h, _, _ := testServerOn(t, &platform.Fake{AdminSessions: []string{adminSID}}, stateDir, func() error { return nil })
	for _, path := range []string{"/users?user=alice", "/users?user=alice&revoke=AKTEST"} {
		t.Run(path, func(t *testing.T) {
			body := call(t, h, "GET", path, "", nil).Body.String()
			if got := regexp.MustCompile(`Created [\d-]+`).FindAllString(body, -1); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != "Created 2026-12-20" }) {
				t.Errorf("GET %s says %q of a key made at 21:00 on 2026-12-20, want Created 2026-12-20", path, got)
			}
		})
	}
}

// Create key marks its label as wrong only when the label is what was refused.
func TestConsoleCreateKeyMarksOnlyAWrongLabel(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return nil })
	if err := reg.AddSpace(registry.Space{Name: "here", Path: t.TempDir(), Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		why, want string
		fields    url.Values
		marked    bool
	}{
		{"a label that is too long", "A label is at most 64 characters", url.Values{"key": {"alice"}, "label": {strings.Repeat("x", 65)}}, true},
		{"no bucket ticked", "in at least one bucket", url.Values{"key": {"alice"}, "reach": {"some"}}, false},
		{"a bucket that is gone", "There is no bucket named gone.", url.Values{"key": {"alice"}, "reach": {"some"}, "b.gone": {"read"}}, false},
	} {
		t.Run(tc.why, func(t *testing.T) {
			rec := call(t, h, "POST", "/keys", form, strings.NewReader(tc.fields.Encode()))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("Create key with %s = %d, want 400 and %q:\n%s", tc.why, rec.Code, tc.want, rec.Body)
			}
			if marked := strings.Contains(rec.Body.String(), `<input class="field err" id="label"`); marked != tc.marked {
				t.Errorf("Create key with %s marks the label as wrong: %v, want %v", tc.why, marked, tc.marked)
			}
		})
	}
}

// A failed Turn off, sent as the key's row sends it, is said in the user's panel, which stays open: the
// page's banner would be behind it, or the panel gone.
func TestConsoleFailedTurnOffStaysInTheUserPanel(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return errors.New("apply-failed") })
	if _, err := reg.CreateKey("alice", "laptop", registry.FullAccess); err != nil {
		t.Fatal(err)
	}
	panel := call(t, h, "GET", "/users?user=alice", "", nil).Body.String()
	row := regexp.MustCompile(`<form method="post" action="` + Path + `/keys/off">.*?</form>`).FindString(panel)
	fields := url.Values{}
	for _, in := range regexp.MustCompile(`name="([^"]*)" value="([^"]*)"`).FindAllStringSubmatch(row, -1) {
		fields.Set(in[1], in[2])
	}

	rec := call(t, h, "POST", "/keys/off", form, strings.NewReader(fields.Encode()))

	inPanel := regexp.MustCompile(`id="dlg-title">alice</h2>(?s:.*?)<div class="dlg-b">\s*<p class="ferr" role="alert">[^<]*apply-failed`)
	if body := rec.Body.String(); rec.Code != http.StatusInternalServerError || !inPanel.MatchString(body) || strings.Count(body, `role="alert"`) != 1 {
		t.Errorf("a failed Turn off with %v = %d, want 500 and the error once, at the top of alice's panel:\n%s", fields, rec.Code, body)
	}
}

// Dismiss leads to the same page without the message: the panel under it stays open, and does not animate in again.
func TestConsoleDismissKeepsThePanel(t *testing.T) {
	h, reg, _ := testServer(t, func() error { return nil })
	if err := reg.AddSpace(registry.Space{Name: "here", Path: t.TempDir(), Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	dismiss := regexp.MustCompile(`<a class="btn sm" href="([^"]*)">Dismiss</a>`)
	for path, want := range map[string]string{
		"/users?user=alice&still=1&done=key-off&name=laptop": Path + "/users?still=1&user=alice",
		"/users?done=user-removed&name=bob":                  Path + "/users",
		"/buckets?in=here&done=bucket-removed&name=x":        Path + "/buckets?in=here",
	} {
		t.Run(path, func(t *testing.T) {
			m := dismiss.FindStringSubmatch(call(t, h, "GET", path, "", nil).Body.String())
			if m == nil {
				t.Errorf("GET %s has no Dismiss link", path)
				return
			}
			if got := html.UnescapeString(m[1]); got != want {
				t.Errorf("Dismiss on %s leads to %s, want %s", path, got, want)
			}
		})
	}
}

// Buckets shown for one space stay so through a bucket's panel, its confirm and Create bucket: every
// link and form there carries the space filter, and so does the page a change leads to.
func TestConsoleBucketsKeepTheSpaceFilter(t *testing.T) {
	nas := &platform.Fake{AdminSessions: []string{adminSID}}
	stateDir := t.TempDir()
	_, reg, history := testServerOn(t, nas, stateDir, nil)
	for _, name := range []string{"here", "other"} {
		if err := reg.AddSpace(registry.Space{Name: name, Path: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.AddBucket(registry.Bucket{Name: "photos", Space: "here", Dir: "photos"}); err != nil {
		t.Fatal(err)
	}
	// Not served, so that the row and the panel have their Retry form too.
	h := New(reg, nas, stateDir, func() error { return nil }, func() {}, func() *BackupResult { return nil },
		func() map[string]string { return map[string]string{"photos": "its folder is missing"} },
		func() map[string]time.Time { return nil }, history, S3{Scheme: "http", Port: "7070"})

	links := regexp.MustCompile(`<a [^>]*href="` + Path + `(/buckets\?[^"]*)"`)
	for path, want := range map[string][]string{
		"/buckets?in=here":                           {"/buckets?new=1&in=here", "/buckets?edit=photos&in=here"},
		"/buckets?in=here&edit=photos":               {"/buckets?in=here", "/buckets?edit=photos&remove=photos&still=1&in=here"},
		"/buckets?in=here&edit=photos&remove=photos": {"/buckets?edit=photos&still=1&in=here"},
		"/buckets?in=here&remove=photos":             {"/buckets?in=here"},
		"/buckets?in=here&new=1":                     {"/buckets?in=here"},
	} {
		t.Run(path, func(t *testing.T) {
			body := call(t, h, "GET", path, "", nil).Body.String()
			var got []string
			for _, m := range links.FindAllStringSubmatch(body, -1) {
				link := html.UnescapeString(m[1])
				if !strings.Contains(link, "in=here") {
					t.Errorf("GET %s links to %s, without the filter", path, link)
				}
				got = append(got, link)
			}
			for _, link := range want {
				if !slices.Contains(got, link) {
					t.Errorf("GET %s links to %q, want %s among them", path, got, link)
				}
			}
			forms, carried := strings.Count(body, `<form method="post"`), strings.Count(body, `<input type="hidden" name="in" value="here">`)
			if forms == 0 || forms != carried {
				t.Errorf("GET %s has %d forms, and %d carry the filter", path, forms, carried)
			}
		})
	}

	for _, change := range []struct{ path, fields, want string }{
		{"/buckets/retry", "in=here", "/buckets?done=still-closed&in=here"},
		{"/buckets/retry", "in=here&edit=photos", "/buckets?edit=photos&in=here&still=1"},
		{"/buckets/remove", "in=here&edit=photos&remove=photos", "/buckets?done=bucket-removed&in=here&name=photos"},
		{"/buckets", "in=here&new=1&name=first&space=here&folder=/new", "/buckets?done=bucket-created&in=here&name=first"},
		// Kept, the filter would leave the new bucket out of the list.
		{"/buckets", "in=here&new=1&name=second&space=other&folder=/new", "/buckets?done=bucket-created&name=second"},
	} {
		t.Run(change.path+" "+change.fields, func(t *testing.T) {
			rec := call(t, h, "POST", change.path, form, strings.NewReader(change.fields))
			if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != Path+change.want {
				t.Errorf("POST %s with %s = %d to %q, want 303 to %s", change.path, change.fields, rec.Code, got, Path+change.want)
			}
		})
	}
}
