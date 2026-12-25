package platform

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestQNAPLookupUser(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skipf("cannot name the current user: %v", err)
	}
	var q QNAP
	var _ Platform = &q

	got, err := q.LookupUser(t.Context(), me.Username)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != me.Username || strconv.Itoa(got.UID) != me.Uid || strconv.Itoa(got.GID) != me.Gid {
		t.Errorf("LookupUser(%s) = %+v, want uid %s gid %s", me.Username, got, me.Uid, me.Gid)
	}
	if _, cached := q.users[me.Username]; !cached {
		t.Error("the result was not cached")
	}

	// Names that are not users, including a uid, which getent would resolve.
	for _, name := range []string{"no-such-user-for-open-s3-for-q", strconv.Itoa(os.Getuid()), "", "-s", "a:b"} {
		t.Run(name, func(t *testing.T) {
			if _, err := q.LookupUser(t.Context(), name); !errors.Is(err, ErrUserNotFound) {
				t.Errorf("LookupUser(%q) err = %v, want ErrUserNotFound", name, err)
			}
		})
	}
}

// A user the admin makes in QTS right after a lookup that found no one resolves at once.
func TestQNAPLookupUserFindsAUserMadeAfterAMiss(t *testing.T) {
	standIn := filepath.Join(t.TempDir(), "getent")
	if err := os.WriteFile(standIn, []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := getentProgram
	getentProgram = standIn
	t.Cleanup(func() { getentProgram = real })
	var q QNAP

	if _, err := q.LookupUser(t.Context(), "bob"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("before bob exists: LookupUser err = %v, want ErrUserNotFound", err)
	}
	if err := os.WriteFile(standIn, []byte("#!/bin/sh\necho 'bob:x:1002:100:bob:/share/homes/bob:/bin/sh'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := q.LookupUser(t.Context(), "bob")
	if err != nil || got != (User{Name: "bob", UID: 1002, GID: 100}) {
		t.Errorf("after bob is made: LookupUser = %+v, %v; want bob with uid 1002 gid 100", got, err)
	}
}

// A getent that fails says why, and the error says it too.
func TestQNAPLookupUserErrorSaysWhyGetentFailed(t *testing.T) {
	standIn := filepath.Join(t.TempDir(), "getent")
	if err := os.WriteFile(standIn, []byte("#!/bin/sh\necho 'directory server unreachable' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := getentProgram
	getentProgram = standIn
	t.Cleanup(func() { getentProgram = real })

	_, err := (&QNAP{}).LookupUser(t.Context(), "bob")
	if err == nil || !strings.Contains(err.Error(), "directory server unreachable") {
		t.Errorf("LookupUser err = %v, want one that holds getent's message", err)
	}
}

// The share root in the form `ls -l /share` shows it on the NAS, with other names.
func TestQNAPShares(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"VOL1_DATA/Public", "VOL1_DATA/My Media", "VOL1_DATA/.timemachine", "Elsewhere/cloud", "Plain"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"Public":         "VOL1_DATA/Public",
		"My Media":       "VOL1_DATA/My Media",
		"TMBackup":       "VOL1_DATA/.timemachine",
		"Gone":           "VOL1_DATA/missing",
		"Cloud (a@b.cd)": "Elsewhere/cloud",
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	real := shareRoot
	shareRoot = root
	t.Cleanup(func() { shareRoot = real })

	got, err := (&QNAP{}).Shares(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Share{{"My Media", filepath.Join(root, "My Media")}, {"Public", filepath.Join(root, "Public")}}
	if !slices.Equal(got, want) {
		t.Errorf("Shares = %+v, want %+v", got, want)
	}
}

// The line is in the form `getent group everyone` prints it on the NAS, with other names.
func TestGroupMembers(t *testing.T) {
	for line, want := range map[string][]string{
		"everyone:x:100:admin,carol,bob\n": {"admin", "bob", "carol"},
		"everyone:x:100:admin,carol,bob":   {"admin", "bob", "carol"},
		"everyone:x:100:\n":                nil,
	} {
		t.Run(strings.TrimSpace(line), func(t *testing.T) {
			got, err := groupMembers(line)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("groupMembers(%q) = %q, %v; want %q", line, got, err, want)
			}
		})
	}
	if _, err := groupMembers("not a group line"); err == nil {
		t.Error("groupMembers accepted a line that is not a group")
	}
}

func TestFakeAccounts(t *testing.T) {
	var f Fake
	f.SetUser(User{Name: "carol"})
	f.SetUser(User{Name: "alice"})
	got, err := f.Accounts(t.Context())
	if err != nil || !slices.Equal(got, []string{"alice", "carol"}) {
		t.Errorf("Accounts = %q, %v; want alice and carol", got, err)
	}
}

// The lines are in the form QTS writes them, with other names.
func TestWritableExports(t *testing.T) {
	const exports = `# written by QTS
"/share/NFSv=4" *(no_subtree_check,no_root_squash,insecure,fsid=0)
"/share/ZFS1_DATA/media" 10.0.0.5(sec=sys,rw,async,no_root_squash,fsid=aa)
"/share/NFSv=4/media" 10.0.0.5(sec=sys,rw,async,nohide,fsid=ab)
"/share/ZFS2_DATA/read only" 10.0.0.5(sec=sys,ro,async,fsid=ac) 10.0.0.6(sec=sys,ro,fsid=ad)
"/share/ZFS3_DATA/mixed" 10.0.0.5(sec=sys,ro,fsid=ae) 10.0.0.6(sec=sys,rw,fsid=af)
`
	got := writableExports(exports)
	want := []string{"/share/ZFS1_DATA/media", "/share/NFSv=4/media", "/share/ZFS3_DATA/mixed"}
	if !slices.Equal(got, want) {
		t.Fatalf("writableExports = %q, want %q", got, want)
	}
	file := filepath.Join(t.TempDir(), "exports")
	if err := os.WriteFile(file, []byte(exports), 0o644); err != nil {
		t.Fatal(err)
	}
	real := exportsFile
	exportsFile = file
	t.Cleanup(func() { exportsFile = real })
	for dir, want := range map[string]bool{
		"/share/ZFS1_DATA/media":        true,
		"/share/ZFS1_DATA/media/bucket": true,  // inside an export
		"/share/ZFS1_DATA":              true,  // holds an export
		"/share/ZFS1_DATA/media2":       false, // only shares a prefix of the name
		"/share/ZFS2_DATA/read only":    false,
	} {
		t.Run(dir, func(t *testing.T) {
			if got, err := (&QNAP{}).WritableOverNFS(dir); err != nil || got != want {
				t.Errorf("%s: WritableOverNFS = %v, %v; want %v", dir, got, err, want)
			}
		})
	}
}

// A stand-in for the QTS login program that answers in the forms it has on
// the NAS: header lines, then XML. It knows the session of one
// administrator and of one plain user; "nonroot" gets the answer the program
// gives when it is not run as root, "quiet" the same answer with nothing on
// standard error, and "crash" a failure that says why on standard error.
const loginStandIn = `#!/bin/sh
read -r form
[ "$CONTENT_LENGTH" = "${#form}" ] || { echo "bad CONTENT_LENGTH" >&2; exit 3; }
[ "$(pwd)" = "$(dirname "$0")" ] || { echo "wrong directory" >&2; exit 4; }
printf 'Content-type: text/xml\n\n<?xml version="1.0" encoding="UTF-8" ?>\n<QDocRoot version="1.0">\n'
case "$form" in
"service=100&sid=boss") echo '<authPassed><![CDATA[1]]></authPassed><isAdmin><![CDATA[1]]></isAdmin><user><![CDATA[boss]]></user>' ;;
"service=100&sid=alice") echo '<authPassed><![CDATA[1]]></authPassed><isAdmin><![CDATA[0]]></isAdmin>' ;;
"service=100&sid=nonroot") echo "semop: Permission denied" >&2
	echo '<authPassed><![CDATA[0]]></authPassed><isAdmin><![CDATA[1]]></isAdmin><authMessage><![CDATA[auth error]]></authMessage><authMessageRet><![CDATA[-4]]></authMessageRet>' ;;
"service=100&sid=quiet") echo '<authPassed><![CDATA[0]]></authPassed><authMessage><![CDATA[auth error]]></authMessage>' ;;
"service=100&sid=crash") echo "database is locked" >&2; exit 1 ;;
"service=100&sid=empty") ;;
*) echo '<authPassed><![CDATA[0]]></authPassed>' ;;
esac
echo '</QDocRoot>'
`

func TestQNAPAdminSession(t *testing.T) {
	standIn := filepath.Join(t.TempDir(), "authLogin.cgi")
	if err := os.WriteFile(standIn, []byte(loginStandIn), 0o755); err != nil {
		t.Fatal(err)
	}
	real := loginCGI
	loginCGI = standIn
	t.Cleanup(func() { loginCGI = real })
	var q QNAP

	for _, tc := range []struct {
		name, sid     string
		want, wantErr bool
	}{
		{"an administrator's session", "boss", true, false},
		{"an unknown session", "made-up", false, false},
		{"no session", "", false, false},
		{"the session of a user who is not an administrator", "alice", false, false},
		{"the program is not root", "nonroot", false, true},
		{"an answer without the field", "empty", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.AdminSession(t.Context(), tc.sid)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("%s: AdminSession = %v, %v; want %v, error %v", tc.name, got, err, tc.want, tc.wantErr)
			}
		})
	}

	if _, err := q.AdminSession(t.Context(), "crash"); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Errorf("a program that fails: AdminSession err = %v, want one that holds its standard error", err)
	}
	if _, err := q.AdminSession(t.Context(), "quiet"); err == nil || strings.HasSuffix(err.Error(), "; ") {
		t.Errorf("an error message with nothing on standard error: AdminSession err = %q, want one with no trailing separator", err)
	}

	loginCGI = filepath.Join(t.TempDir(), "missing")
	if ok, err := q.AdminSession(t.Context(), "boss"); ok || err == nil {
		t.Errorf("a missing login program: AdminSession = %v, %v; want false and an error", ok, err)
	}
}
