package registry

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/versity/versitygw/s3api/utils"
)

// mustOpen opens the registry at path and fails the test if it cannot.
func mustOpen(t *testing.T, path string) *Registry {
	t.Helper()
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCreateKeySurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r := mustOpen(t, path)
	a, err := r.CreateKey("alice", "", FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.CreateKey("alice", "", FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.AccessKey) != 20 || len(a.SecretKey) != 40 {
		t.Errorf("key lengths = %d and %d, want 20 and 40", len(a.AccessKey), len(a.SecretKey))
	}
	if a.AccessKey == b.AccessKey || a.SecretKey == b.SecretKey {
		t.Error("two created keys are not distinct")
	}

	reopened := mustOpen(t, path)
	for _, want := range []Key{a, b} {
		got, ok := reopened.Key(want.AccessKey)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("after reopen Key(%s) = %+v, %v; want %+v", want.AccessKey, got, ok, want)
		}
	}
	if _, ok := reopened.Key("NOSUCHKEY"); ok {
		t.Error("an unknown access key was found")
	}
}

func TestFileIsPrivateAndLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.json")
	r := mustOpen(t, path)
	if _, err := r.CreateKey("alice", "", FullAccess); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("registry file mode = %o, want 600: it holds secrets", mode)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("state directory holds %d entries, want only the registry file", len(entries))
	}
}

func TestOpenRejectsDamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"keys": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("Open returned nil for a damaged file; it must not start with an empty registry")
	}
}

func TestCreateKeyFailureChangesNothing(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "missing-dir", "registry.json"))
	k, err := r.CreateKey("alice", "", FullAccess)
	if err == nil {
		t.Fatal("CreateKey returned nil although the file cannot be written")
	}
	if !reflect.DeepEqual(k, Key{}) {
		t.Errorf("CreateKey returned a key that was never saved: %s of %s", k.AccessKey[:min(4, len(k.AccessKey))], k.User)
	}
	if len(r.State().Keys) != 0 {
		t.Error("a key that could not be saved is still in memory")
	}
	if _, err := r.CreateKey("", "", FullAccess); err == nil {
		t.Error("CreateKey accepted an empty user name")
	}
}

func TestCreateKeyLabel(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	for label, want := range map[string]string{
		"  backups from the laptop \n": "backups from the laptop",
		"":                             "",
		strings.Repeat("é", 64):        strings.Repeat("é", 64),
	} {
		t.Run(fmt.Sprintf("accepted, %d bytes", len(label)), func(t *testing.T) {
			k, err := r.CreateKey("alice", label, FullAccess)
			if err != nil || k.Label != want {
				t.Errorf("CreateKey with label %q = %q, %v; want %q", label, k.Label, err, want)
			}
		})
	}
	accepted := len(r.State().Keys)
	for name, label := range map[string]string{
		"65 characters":    strings.Repeat("a", 65),
		"a newline inside": "two\nlines",
		"an escape inside": "red \x1b[31m",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := r.CreateKey("alice", label, FullAccess); !errors.Is(err, ErrInvalid) {
				t.Errorf("CreateKey with a label of %s: err = %v, want ErrInvalid", name, err)
			}
		})
	}
	if n := len(r.State().Keys); n != accepted {
		t.Errorf("the registry holds %d keys, want the %d with an accepted label", n, accepted)
	}
}

// A file written before keys had labels.
func TestOpenFileWithoutLabels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	old := `{"keys": [{"access_key": "AKOLD", "secret_key": "s", "user": "alice", "created": "2026-11-01T00:00:00Z"}], "spaces": [], "buckets": []}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r := mustOpen(t, path)
	if k, ok := r.Key("AKOLD"); !ok || k.User != "alice" || k.Label != "" {
		t.Errorf("Key(AKOLD) = %+v, %v; want alice's key without a label", k, ok)
	}
}

// A bucket name may hold single dots, as S3 allows, and the refusal says so.
func TestBucketNameDots(t *testing.T) {
	if err := CheckBucketName("logs.example"); err != nil {
		t.Errorf("CheckBucketName(logs.example) = %v, want nil", err)
	}
	if err := CheckBucketName("a..b"); err == nil || !strings.Contains(err.Error(), "single dots") {
		t.Errorf("CheckBucketName(a..b) = %v, want a refusal that names single dots", err)
	}
}

// A name that versitygw refuses in every request is refused here too, and only that form of dots
// and digits.
func TestBucketNameLikeAnAddress(t *testing.T) {
	for _, name := range []string{"192.168.1.10", "999.999.999.999", "1.2.3", "1.2.3.4.5", "1.2.3.1234", "v1.2.3.4"} {
		t.Run(name, func(t *testing.T) {
			if got, want := CheckBucketName(name) == nil, utils.IsValidBucketName(name); got != want {
				t.Errorf("CheckBucketName(%s) accepts it: %v; versitygw: %v", name, got, want)
			}
		})
	}
}

// A bucket saved before its name was refused does not stop the start, and can be removed.
func TestOpenFileWithABucketNamedLikeAnAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	old := `{"keys": {}, "spaces": [{"name": "ssd", "path": "/share/ssd", "users": []}], "buckets": [{"name": "192.168.1.10", "space": "ssd", "dir": "a"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r := mustOpen(t, path)
	if err := r.AddBucket(Bucket{Name: "other", Space: "ssd", Dir: "b"}); err != nil {
		t.Errorf("a bucket beside it: %v", err)
	}
	if err := r.RemoveBucket("192.168.1.10"); err != nil {
		t.Errorf("removing it: %v", err)
	}
}

func TestSpacesAndBucketsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r := mustOpen(t, path)
	ssd := Space{Name: "ssd", Path: "/share/ssd", Users: []string{"alice", "bob"}}
	cache := Bucket{Name: "build-cache", Space: "ssd", Dir: "builds/cache"}
	if err := r.AddSpace(ssd); err != nil {
		t.Fatal(err)
	}
	if err := r.AddBucket(cache); err != nil {
		t.Fatal(err)
	}

	reopened := mustOpen(t, path)
	got := reopened.State()
	if !reflect.DeepEqual(got.Spaces, []Space{ssd}) || !reflect.DeepEqual(got.Buckets, []Bucket{cache}) {
		t.Fatalf("after reopen: spaces %+v, buckets %+v", got.Spaces, got.Buckets)
	}

	// State is a copy: changing it must not change the registry.
	got.Spaces[0].Users[0] = "mallory"
	if reopened.State().Spaces[0].Users[0] != "alice" {
		t.Error("editing the returned State changed the registry")
	}
}

func TestAddRejectsBadInput(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	if err := r.AddSpace(Space{Name: "ssd", Path: "/share/ssd"}); err != nil {
		t.Fatal(err)
	}
	if err := r.AddBucket(Bucket{Name: "taken", Space: "ssd", Dir: "taken"}); err != nil {
		t.Fatal(err)
	}

	for name, sp := range map[string]Space{
		"no name":       {Path: "/share/x"},
		"relative path": {Name: "x", Path: "share/x"},
		"name taken":    {Name: "ssd", Path: "/share/other"},
	} {
		t.Run("space: "+name, func(t *testing.T) {
			if err := r.AddSpace(sp); err == nil {
				t.Errorf("AddSpace accepted a space with %s", name)
			}
		})
	}
	for name, b := range map[string]Bucket{
		"name taken":          {Name: "taken", Space: "ssd", Dir: "other"},
		"unknown space":       {Name: "fine", Space: "hdd", Dir: "fine"},
		"upper case name":     {Name: "Fine", Space: "ssd", Dir: "fine"},
		"too short a name":    {Name: "ab", Space: "ssd", Dir: "fine"},
		"two dots together":   {Name: "a..b", Space: "ssd", Dir: "fine"},
		"folder outside":      {Name: "fine", Space: "ssd", Dir: "../elsewhere"},
		"absolute folder":     {Name: "fine", Space: "ssd", Dir: "/etc"},
		"folder is the root":  {Name: "fine", Space: "ssd", Dir: ""},
		"folder is a dot":     {Name: "fine", Space: "ssd", Dir: "."},
		"folder is dot slash": {Name: "fine", Space: "ssd", Dir: "./"},
		"folder climbs back":  {Name: "fine", Space: "ssd", Dir: "a/.."},
	} {
		t.Run("bucket: "+name, func(t *testing.T) {
			if err := r.AddBucket(b); err == nil {
				t.Errorf("AddBucket accepted a bucket with %s", name)
			}
		})
	}
	if got := r.State(); len(got.Spaces) != 1 || len(got.Buckets) != 1 {
		t.Errorf("rejected input changed the state: %+v", got)
	}
}

func TestRemoveAndChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r := mustOpen(t, path)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.AddSpace(Space{Name: "ssd", Path: "/share/ssd", Users: []string{"alice"}}))
	must(r.AddBucket(Bucket{Name: "one", Space: "ssd", Dir: "one"}))
	key, err := r.CreateKey("alice", "", FullAccess)
	must(err)

	must(r.SetSpaceUsers("ssd", []string{"bob", "carol"}))
	if err := r.RemoveSpace("ssd"); err == nil {
		t.Error("a space that still has a bucket was removed")
	}
	must(r.RemoveBucket("one"))
	must(r.DeleteKey(key.AccessKey))

	reopened := mustOpen(t, path)
	got := reopened.State()
	if len(got.Buckets) != 0 || len(got.Keys) != 0 || !reflect.DeepEqual(got.Spaces[0].Users, []string{"bob", "carol"}) {
		t.Errorf("after reopen: %+v", got)
	}
	must(r.RemoveSpace("ssd"))

	for name, err := range map[string]error{
		"DeleteKey":     r.DeleteKey("NOSUCHKEY"),
		"SetSpaceUsers": r.SetSpaceUsers("gone", nil),
		"RemoveSpace":   r.RemoveSpace("gone"),
		"RemoveBucket":  r.RemoveBucket("gone"),
	} {
		t.Run(name, func(t *testing.T) {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s of something missing: err = %v, want ErrNotFound", name, err)
			}
		})
	}
}

// Removing a user takes it off every list and deletes its keys in one saved
// change; other users keep theirs.
func TestRemoveUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r := mustOpen(t, path)
	for _, sp := range []Space{
		{Name: "one", Path: "/share/one", Users: []string{"alice", "bob"}},
		{Name: "two", Path: "/share/two", Users: []string{"alice"}},
	} {
		if err := r.AddSpace(sp); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{"alice", "alice", "bob"} {
		if _, err := r.CreateKey(user, "", FullAccess); err != nil {
			t.Fatal(err)
		}
	}

	if err := r.RemoveUser("alice"); err != nil {
		t.Fatal(err)
	}

	reopened := mustOpen(t, path)
	got := reopened.State()
	if len(got.Keys) != 1 || got.Keys[0].User != "bob" || !reflect.DeepEqual(got.Spaces[0].Users, []string{"bob"}) || len(got.Spaces[1].Users) != 0 {
		t.Errorf("after RemoveUser and reopen: %+v", got)
	}
	if err := r.RemoveUser("alice"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RemoveUser of a user on no list and with no key: err = %v, want ErrNotFound", err)
	}
}

func TestBackupSurvivesReopenAndClears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r := mustOpen(t, path)
	want := Backup{Folder: "/share/Backups/s3", Password: "twelve chars", Keep: 30}
	if err := r.SetBackup(want); err != nil {
		t.Fatal(err)
	}
	reopened := mustOpen(t, path)
	if got := reopened.State().Backup; got == nil || *got != want {
		t.Fatalf("after reopen Backup = %+v, want %+v", got, want)
	}
	if err := reopened.ClearBackup(); err != nil {
		t.Fatal(err)
	}
	if got := reopened.State().Backup; got != nil {
		t.Errorf("after ClearBackup Backup = %+v, want nil", got)
	}
	if err := reopened.ClearBackup(); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClearBackup when off: err = %v, want ErrNotFound", err)
	}
}

func TestSetBackupRefusals(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	for name, b := range map[string]Backup{
		"relative folder":         {Folder: "Backups", Password: "twelve chars", Keep: 30},
		"no password":             {Folder: "/share/Backups", Keep: 30},
		"11 characters, 12 bytes": {Folder: "/share/Backups", Password: "élevenchars", Keep: 30},
		"keep 0":                  {Folder: "/share/Backups", Password: "twelve chars", Keep: 0},
		"keep more than 365":      {Folder: "/share/Backups", Password: "twelve chars", Keep: 366},
	} {
		t.Run(name, func(t *testing.T) {
			if err := r.SetBackup(b); !errors.Is(err, ErrInvalid) {
				t.Errorf("SetBackup with %s: err = %v, want ErrInvalid", name, err)
			}
		})
	}
	if got := r.State().Backup; got != nil {
		t.Errorf("refused backups were saved: %+v", got)
	}
}

// A file written before the backup setting.
func TestOpenFileWithoutBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte(`{"keys": [], "spaces": [], "buckets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := mustOpen(t, path)
	if got := r.State().Backup; got != nil {
		t.Errorf("Backup = %+v, want nil: off", got)
	}
}

// State is a copy: changing its backup must not change the registry.
func TestStateBackupIsACopy(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	if err := r.SetBackup(Backup{Folder: "/share/Backups", Password: "twelve chars", Keep: 30}); err != nil {
		t.Fatal(err)
	}
	r.State().Backup.Password = ""
	if got := r.State().Backup.Password; got != "twelve chars" {
		t.Errorf("Password = %q after changing a copy, want it kept", got)
	}
}

// accessRegistry has the space "shared", with alice on its list, and its buckets bucket-a and bucket-b.
func accessRegistry(t *testing.T) *Registry {
	t.Helper()
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	if err := r.AddSpace(Space{Name: "shared", Path: "/share/shared", Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bucket-a", "bucket-b"} {
		if err := r.AddBucket(Bucket{Name: name, Space: "shared", Dir: name}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// level is what the key may do in the bucket, in the registry's current state.
func level(t *testing.T, r *Registry, k Key, bucket string) Level {
	t.Helper()
	st := r.State()
	k, _ = r.Key(k.AccessKey)
	for _, b := range st.Buckets {
		if b.Name == bucket {
			return st.Level(k, b)
		}
	}
	return ""
}

func aliceKey(t *testing.T, r *Registry, a Access) Key {
	t.Helper()
	k, err := r.CreateKey("alice", "", a)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var bucketAReadOnly = Access{Buckets: map[string]Level{"bucket-a": ReadOnly}}

func TestFullAccessIsReadWriteInEveryBucketOfTheSpaces(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, FullAccess)
	if level(t, r, k, "bucket-a") != ReadWrite || level(t, r, k, "bucket-b") != ReadWrite {
		t.Error("a key with full access is not read and write in both buckets")
	}
}

func TestEveryBucketReadOnly(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, Access{Every: ReadOnly})
	if level(t, r, k, "bucket-a") != ReadOnly || level(t, r, k, "bucket-b") != ReadOnly {
		t.Error("a key read only in every bucket is not read only in both")
	}
}

func TestEachNamedBucketHasItsOwnLevel(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, Access{Buckets: map[string]Level{"bucket-a": ReadOnly, "bucket-b": ReadWrite}})
	if level(t, r, k, "bucket-a") != ReadOnly || level(t, r, k, "bucket-b") != ReadWrite {
		t.Error("the levels are not the ones named per bucket")
	}
}

func TestBucketNotNamedIsNotReached(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, bucketAReadOnly)
	if got := level(t, r, k, "bucket-b"); got != "" {
		t.Errorf("level in bucket-b = %q, want none", got)
	}
}

func TestZeroAccessReachesNoBucket(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, Access{})
	if level(t, r, k, "bucket-a") != "" || level(t, r, k, "bucket-b") != "" {
		t.Error("a key with no access reaches a bucket")
	}
}

// Access only narrows what the space list allows.
func TestAccessToABucketOutsideTheUsersSpacesIsRefused(t *testing.T) {
	r := accessRegistry(t)
	if _, err := r.CreateKey("bob", "", bucketAReadOnly); !errors.Is(err, ErrInvalid) {
		t.Errorf("a key of bob, on no space, read only in bucket-a: err = %v, want ErrInvalid", err)
	}
}

func TestAccessToAnUnknownBucketIsRefused(t *testing.T) {
	r := accessRegistry(t)
	if _, err := r.CreateKey("alice", "", Access{Buckets: map[string]Level{"no-such-bucket": ReadOnly}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

func TestUnknownLevelIsRefused(t *testing.T) {
	r := accessRegistry(t)
	if _, err := r.CreateKey("alice", "", Access{Buckets: map[string]Level{"bucket-a": "delete"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

func TestEveryBucketTogetherWithNamedBucketsIsRefused(t *testing.T) {
	r := accessRegistry(t)
	if _, err := r.CreateKey("alice", "", Access{Every: ReadOnly, Buckets: map[string]Level{"bucket-a": ReadWrite}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

func TestAccessSurvivesReopen(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, Access{Buckets: map[string]Level{"bucket-a": ReadOnly, "bucket-b": ReadWrite}})
	got, _ := mustOpen(t, r.path).Key(k.AccessKey)
	if !reflect.DeepEqual(got, k) {
		t.Errorf("reopened key = %+v, want %+v", got, k)
	}
}

func TestSetKeyAccessReplacesTheAccess(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, FullAccess)
	if err := r.SetKeyAccess(k.AccessKey, bucketAReadOnly); err != nil {
		t.Fatal(err)
	}
	if level(t, r, k, "bucket-a") != ReadOnly || level(t, r, k, "bucket-b") != "" {
		t.Error("after SetKeyAccess the key is not read only in bucket-a alone")
	}
}

func TestSetKeyAccessOfAnUnknownKeyIsNotFound(t *testing.T) {
	r := accessRegistry(t)
	if err := r.SetKeyAccess("NOPE", FullAccess); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// A key whose only bucket is removed reaches none, and a new bucket under the old name stays out of reach.
func TestRemovedBucketLeavesTheAccessAndNeverWidensIt(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, bucketAReadOnly)
	if err := r.RemoveBucket("bucket-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.AddBucket(Bucket{Name: "bucket-a", Space: "shared", Dir: "other"}); err != nil {
		t.Fatal(err)
	}
	if level(t, r, k, "bucket-a") != "" || level(t, r, k, "bucket-b") != "" {
		t.Error("the key reaches a bucket after its only bucket was removed")
	}
}

// Taken off a space and put back, a user's keys do not get the space's named buckets back.
func TestUserTakenOffASpaceLosesItsNamedBuckets(t *testing.T) {
	r := accessRegistry(t)
	k := aliceKey(t, r, bucketAReadOnly)
	if err := r.SetSpaceUsers("shared", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSpaceUsers("shared", []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	if got := level(t, r, k, "bucket-a"); got != "" {
		t.Errorf("level in bucket-a after alice was taken off and put back = %q, want none", got)
	}
}

// A file of 0.4.0 lists its keys; each had full access, and still has.
func TestKeyFromAFileOfAListHasFullAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	old := `{"keys":[{"access_key":"AKOLD","secret_key":"s","user":"alice","created":"2026-11-01T00:00:00Z"}],` +
		`"spaces":[{"name":"shared","path":"/share/shared","users":["alice"]}],"buckets":[{"name":"bucket-a","space":"shared","dir":"a"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := mustOpen(t, path).Key("AKOLD"); !reflect.DeepEqual(got.Access, FullAccess) {
		t.Errorf("access of a key from a list = %+v, want full access", got.Access)
	}
}

// The file is written by access key ID, so keys that a file made by hand gives none, or another one
// than their name, would be lost at the next save.
func TestOpenRejectsAKeyWithoutItsID(t *testing.T) {
	for name, keys := range map[string]string{
		"no access_key":           `{"AK1": {"secret_key": "s", "user": "alice"}, "AK2": {"secret_key": "s", "user": "bob"}}`,
		"another key's":           `{"AK1": {"access_key": "AK1", "user": "alice"}, "AK2": {"access_key": "AK1", "user": "bob"}}`,
		"no access_key in a list": `[{"secret_key": "s", "user": "alice"}, {"secret_key": "s", "user": "bob"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.json")
			if err := os.WriteFile(path, []byte(`{"keys": `+keys+`, "spaces": [], "buckets": []}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "access_key") {
				t.Errorf("Open of a file with %s: err = %v, want one that names access_key", name, err)
			}
		})
	}
}

// A server of 0.4.0 reads keys as a list. The file keeps them in an object, which it cannot read,
// so after a downgrade it stops instead of giving a limited key full access.
func TestFileKeepsKeysWhereAListReaderFails(t *testing.T) {
	r := accessRegistry(t)
	aliceKey(t, r, bucketAReadOnly)
	data, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	var older struct {
		Keys []struct {
			AccessKey string `json:"access_key"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(data, &older); err == nil {
		t.Errorf("a reader that expects a list of keys reads the file:\n%s", data)
	}
}

// FuzzParse feeds the registry file reader what a damaged file or a restored backup may hold: it
// must not panic, and what it accepts must write and read back to the same file.
func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"keys": [{"access_key": "AKOLD", "secret_key": "s", "user": "alice", "created": "2026-11-01T00:00:00Z"}], "spaces": [], "buckets": []}`))
	f.Add([]byte(`{"keys":{"AK1":{"access_key":"AK1","secret_key":"s","user":"alice","created":"2026-11-01T00:00:00Z"}},` +
		`"spaces":[{"name":"shared","path":"/share/shared","users":["alice"]}],"buckets":[{"name":"bucket-a","space":"shared","dir":"a"}]}`))
	f.Add([]byte(`{"keys": [`))
	f.Add([]byte(`{"keys": 7}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := parse(data)
		if err != nil {
			return // rejecting input is fine; panicking is not
		}
		first, err := s.marshal()
		if err != nil {
			return // a state that cannot be written never reaches the file
		}
		again, err := parse(first)
		if err != nil {
			t.Fatalf("parse(marshal(parse(%q))) failed: %v", data, err)
		}
		second, err := again.marshal()
		if err != nil || string(second) != string(first) {
			t.Fatalf("round trip of %q changed the file:\n%s\nthen:\n%s\n(%v)", data, first, second, err)
		}
	})
}

// The keys keep their order over a restart: the bucket policies list them in it, and one that
// reads differently is written again. Keys made within one second have the same creation time.
func TestKeysKeepTheirOrderAfterARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 8 {
		if _, err := r.CreateKey("alice", "", FullAccess); err != nil {
			t.Fatal(err)
		}
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(r *Registry) (list []string) {
		for _, k := range r.State().Keys {
			list = append(list, k.AccessKey)
		}
		return list
	}
	if got, want := ids(again), ids(r); !slices.Equal(got, want) {
		t.Errorf("keys after a restart are %q, want %q", got, want)
	}
}

// repeated is a random source that gives each of its bytes for one whole read, then zeros.
type repeated []byte

func (b *repeated) Read(p []byte) (int, error) {
	var v byte
	if len(*b) > 0 {
		v, *b = (*b)[0], (*b)[1:]
	}
	for i := range p {
		p[i] = v
	}
	return len(p), nil
}

// aws and mc read a secret that starts with "-" as an option in the commands the console offers.
func TestASecretDoesNotStartWithADash(t *testing.T) {
	r := mustOpen(t, filepath.Join(t.TempDir(), "registry.json"))
	source := rand.Reader
	t.Cleanup(func() { rand.Reader = source })
	rand.Reader = &repeated{0xfb, 0xfb} // 0xfb starts with the six bits of "-"
	k, err := r.CreateKey("alice", "", FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(k.SecretKey, "-") {
		t.Error(`the new secret starts with "-"`)
	}
	if keys := r.State().Keys; len(keys) != 1 {
		t.Errorf("%d keys are saved; want 1", len(keys))
	}
}

// While a change is being written to disk, lookups are answered from the state before it, the
// change has not returned, and a second change waits. Both are kept.
func TestLookupsDoNotWaitForASave(t *testing.T) {
	r := accessRegistry(t)
	key := aliceKey(t, r, FullAccess)

	save := saveFile
	t.Cleanup(func() { saveFile = save })
	saving, release := make(chan struct{}), make(chan struct{})
	saveFile = func(path string, data []byte) error {
		saving <- struct{}{}
		<-release
		return save(path, data)
	}

	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- r.SetKeyOff(key.AccessKey, true) }()
	<-saving
	go func() { second <- r.RemoveBucket("bucket-b") }()

	off := make(chan bool, 1)
	go func() {
		k, _ := r.Key(key.AccessKey)
		off <- k.Off
	}()
	select {
	case off := <-off:
		if off {
			t.Error("the key is off before that is saved")
		}
	case <-time.After(5 * time.Second):
		t.Error("a lookup waits for the save")
	}
	select {
	case err := <-first:
		t.Fatalf("the change returned %v before it was saved", err)
	case <-saving:
		t.Fatal("a second change is being saved beside the first, and does not hold it")
	case <-time.After(100 * time.Millisecond):
	}

	release <- struct{}{}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	<-saving
	release <- struct{}{}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]State{"memory": r.State(), "the file": mustOpen(t, r.path).State()} {
		if !st.Keys[0].Off || len(st.Buckets) != 1 {
			t.Errorf("after both changes %s has the key off: %v, and %d buckets; want true and 1", name, st.Keys[0].Off, len(st.Buckets))
		}
	}
}

// Changes made at once are all kept, in memory and in the file, with lookups going on beside them.
func TestChangesAtOnceAreAllKept(t *testing.T) {
	r := accessRegistry(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			k, err := r.CreateKey("alice", "", FullAccess)
			if err != nil {
				t.Error(err)
			} else if _, ok := r.Key(k.AccessKey); !ok {
				t.Error("a key is not found once CreateKey has returned")
			}
		})
	}
	wg.Wait()
	if inMemory, inFile := len(r.State().Keys), len(mustOpen(t, r.path).State().Keys); inMemory != 20 || inFile != 20 {
		t.Errorf("after 20 keys made at once there are %d in memory and %d in the file", inMemory, inFile)
	}
}
