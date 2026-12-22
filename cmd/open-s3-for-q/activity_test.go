package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// lastUsed returns what a user's panel says about when a key was last used.
func lastUsed(t *testing.T, page, accessKey string) string {
	t.Helper()
	cell := regexp.MustCompile(`<div class="mono">` + regexp.QuoteMeta(accessKey) + `</div><div class="lbl">Access: [^<]*</div></td><td>([^<]*)<div class="lbl">Created \d{4}-\d\d-\d\d</div></td>`)
	m := cell.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the user's panel has no row for the key %s", accessKey)
	}
	return m[1]
}

var aMinute = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d$`)

// usedKeySite is a site whose user alice has a key that signed one request.
func usedKeySite(t *testing.T) (*site, running, registry.Key) {
	t.Helper()
	s := newSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	if err := put(t, gw.client(key.AccessKey, key.SecretKey), "bucket1", "object"); err != nil {
		t.Fatal(err)
	}
	return s, gw, key
}

func TestUsersPageShowsWhenAKeyWasLastUsed(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "alice")
	used := s.addUser(localUser("alice"))
	unused, err := s.reg.CreateKey("alice", "spare", registry.FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	gw := s.start()
	if err := put(t, gw.client(used.AccessKey, used.SecretKey), "bucket1", "object"); err != nil {
		t.Fatal(err)
	}
	browser := gw.adminClient(t)

	page := browser.page("/users?user=alice")
	if got := lastUsed(t, page, used.AccessKey); !aMinute.MatchString(got) {
		t.Errorf("Last used of the key that signed a request = %q, want a date and time", got)
	}
	if got := lastUsed(t, page, unused.AccessKey); got != "Never" {
		t.Errorf("Last used of a key never used = %q, want Never", got)
	}
	browser.page("/users?user=alice&revoke="+used.AccessKey, "Last used ")
	browser.page("/users?user=alice&revoke="+unused.AccessKey, "Never used.")
}

// Writing the bucket policies, which name every key, is not a use of the keys.
func TestApplyingAChangeDoesNotMarkAKeyUsed(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	browser := s.start().adminClient(t)

	browser.must("PUT", "/api/v1/spaces/bucket1-space/users", map[string][]string{"users": {"alice", "bob"}}, nil)
	if got := lastUsed(t, browser.page("/users?user=alice"), key.AccessKey); got != "Never" {
		t.Errorf("Last used after a change = %q, want Never", got)
	}
}

func TestLastUsedOutlivesARestart(t *testing.T) {
	s, gw, key := usedKeySite(t)
	gw.stop()

	page := s.start().adminClient(t).page("/users?user=alice")
	if got := lastUsed(t, page, key.AccessKey); !aMinute.MatchString(got) {
		t.Errorf("Last used after a restart = %q, want a date and time", got)
	}
}

func TestLastUsedFileHoldsNoSecret(t *testing.T) {
	s, gw, key := usedKeySite(t)
	gw.stop()

	data, err := os.ReadFile(filepath.Join(s.stateDir, "last-used.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), key.AccessKey) || strings.Contains(string(data), key.SecretKey) {
		t.Errorf("last-used.json = %s, want the access key and not the secret", data)
	}
}

// A change made in the console and one made through the API are both listed, newest first.
func TestActivityListsChangesNewestFirst(t *testing.T) {
	s, _ := consoleSite(t)
	browser := s.start().adminClient(t)

	browser.done("/spaces", url.Values{"new": {"1"}, "share": {"Docs"}})
	browser.must("DELETE", "/api/v1/spaces/docs", nil, nil)

	page := browser.page("/activity", "Space docs registered", "Space docs removed.")
	if strings.Index(page, "Space docs removed.") > strings.Index(page, "Space docs registered") {
		t.Error("the older change is listed first")
	}
}

func TestActivityNamesAKeyWithoutGivingItAway(t *testing.T) {
	s, _ := consoleSite(t)
	gw := s.start()
	browser := gw.adminClient(t)

	if status, _, _ := browser.submit("/keys", url.Values{"key": {"alice"}}); status != http.StatusOK {
		t.Fatalf("Create key = %d, want 200", status)
	}
	browser.must("POST", "/api/v1/keys", map[string]string{"user": "bob", "label": "laptop"}, nil)

	keys := s.saved().Keys
	unlabelled := keys[slices.IndexFunc(keys, func(k registry.Key) bool { return k.User == "alice" })]
	log, err := os.ReadFile(filepath.Join(s.stateDir, "activity.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.Contains(string(log), k.SecretKey) || strings.Contains(string(log), k.AccessKey) {
			t.Errorf("activity.jsonl holds the secret or the full access key of the key of %s:\n%s", k.User, log)
		}
	}
	browser.page("/activity", "Key "+unlabelled.AccessKey[:4]+"… created for alice.", "Key &#34;laptop&#34; created for bob.")
}

func TestActivityRecordsABucketThatStopsAndComesBack(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	browser := s.start().adminClient(t)
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	browser.done("/buckets/retry", nil)

	browser.page("/activity", "Bucket bucket1 is not served: ", "Bucket bucket1 is served again.")
}

func TestActivityOutlivesARestart(t *testing.T) {
	s, _ := consoleSite(t)
	gw := s.start()
	gw.adminClient(t).done("/spaces", url.Values{"new": {"1"}, "share": {"Docs"}})
	gw.stop()

	s.start().adminClient(t).page("/activity", "Space docs registered")
}

// Overview shows the newest ten entries, and leads to the rest.
func TestOverviewShowsRecentActivity(t *testing.T) {
	gw := newSite(t).start()
	browser := gw.adminClient(t)
	for _, name := range []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8", "s9", "s10", "s11"} {
		browser.must("POST", "/api/v1/spaces", registry.Space{Name: name, Path: t.TempDir()}, nil)
	}

	page := browser.page("/", "Recent activity", "Space s2 registered", "Space s11 registered", `/activity">All activity</a>`)
	if strings.Contains(page, "Space s1 registered") {
		t.Error("Overview shows an eleventh entry")
	}
}

func TestActivityPageWhenNothingHappened(t *testing.T) {
	status, body := newSite(t).start().adminClient(t).get("/activity")
	if status != http.StatusOK || !strings.Contains(body, `<h2 class="h2">Nothing has happened yet</h2>`) {
		t.Errorf("GET /activity on a new install = %d, want 200 with the empty state:\n%s", status, body)
	}
}
