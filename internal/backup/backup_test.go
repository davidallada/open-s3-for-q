package backup

import (
	"archive/tar"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

const password = "backup-password-7Hq2"

// setup makes a state directory as the service leaves it (files 0600, folders 0700), and a backup
// setting with a folder to back it up to.
func setup(t *testing.T) (stateDir string, b registry.Backup) {
	t.Helper()
	old := WorkFactor
	WorkFactor = 10
	t.Cleanup(func() { WorkFactor = old })
	stateDir = t.TempDir()
	for name, data := range map[string]string{
		"registry.json":           `{"keys": []}`,
		"root-key.env":            "OS3Q_ROOT_ACCESS_KEY=x\n",
		"tls/cert.pem":            "cert",
		"tls/key.pem":             "key",
		"registry.json.tmp-12345": "half written",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(stateDir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(stateDir, "buckets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(stateDir, "buckets", "bucket1")); err != nil {
		t.Fatal(err)
	}
	return stateDir, registry.Backup{Folder: t.TempDir(), Password: password, Keep: 3}
}

// entry is a file or folder in a backup.
type entry struct {
	data     string
	mode     int64
	uid, gid int
}

// open decrypts a backup with the password and returns each file and folder in it.
func open(t *testing.T, path, password string) (map[string]entry, error) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id, err := age.NewScryptIdentity(password)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := age.Decrypt(f, id)
	if err != nil {
		return nil, err
	}
	got := map[string]entry{}
	tr := tar.NewReader(plain)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = entry{string(data), hdr.Mode, hdr.Uid, hdr.Gid}
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for _, e := range entries {
		list = append(list, e.Name())
	}
	return list
}

// The backup holds the state's files, without the bucket links and temp files, root's and with
// their modes, so `sudo tar -x -p` restores them as they were; the password opens it.
func TestBackupHoldsTheState(t *testing.T) {
	stateDir, b := setup(t)
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := open(t, filepath.Join(b.Folder, name), password)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]entry{
		"registry.json": {`{"keys": []}`, 0o600, 0, 0},
		"root-key.env":  {"OS3Q_ROOT_ACCESS_KEY=x\n", 0o600, 0, 0},
		"tls/":          {"", 0o700, 0, 0},
		"tls/cert.pem":  {"cert", 0o600, 0, 0},
		"tls/key.pem":   {"key", 0o600, 0, 0},
	}
	if !maps.Equal(got, want) {
		t.Errorf("backup holds %+v, want %+v", got, want)
	}
}

func TestBackupDoesNotOpenWithAnotherPassword(t *testing.T) {
	stateDir, b := setup(t)
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(t, filepath.Join(b.Folder, name), "another-password"); !errors.As(err, new(*age.NoIdentityMatchError)) {
		t.Errorf("decrypt with another password: err = %v, want age.NoIdentityMatchError", err)
	}
}

// The account that copies the share off the NAS reads the backup: it is ciphertext, so it may.
func TestBackupIsReadableByAll(t *testing.T) {
	stateDir, b := setup(t)
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(b.Folder, name))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Errorf("backup mode = %o, want 644", mode)
	}
}

// Only the newest Keep backups stay; other files in the folder are not touched.
func TestBackupKeepsTheNewest(t *testing.T) {
	stateDir, b := setup(t)
	for _, old := range []string{"open-s3-for-q-state-20260101T000000Z.tar.age", "open-s3-for-q-state-20260102T000000Z.tar.age", "open-s3-for-q-state-20260103T000000Z.tar.age", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(b.Folder, old), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"notes.txt", "open-s3-for-q-state-20260102T000000Z.tar.age", "open-s3-for-q-state-20260103T000000Z.tar.age", name}
	if got := names(t, b.Folder); !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// The last backup of each of the newest Keep days stays too, so a day with many changes does not
// push out the days before it.
func TestBackupKeepsTheLastOfEachDay(t *testing.T) {
	stateDir, b := setup(t)
	for _, old := range []string{"20260101T080000Z", "20260102T080000Z", "20260102T200000Z", "20260103T080000Z", "20260103T090000Z", "20260103T100000Z"} {
		if err := os.WriteFile(filepath.Join(b.Folder, "open-s3-for-q-state-"+old+".tar.age"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"open-s3-for-q-state-20260102T200000Z.tar.age", "open-s3-for-q-state-20260103T090000Z.tar.age", "open-s3-for-q-state-20260103T100000Z.tar.age", name}
	if got := names(t, b.Folder); !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// A backup killed midway leaves its temp file; the next backup removes it, but
// not one newer than itself, which another write could still own.
func TestBackupRemovesTheTempFileOfAKilledBackup(t *testing.T) {
	stateDir, b := setup(t)
	killed, newer := ".open-s3-for-q-state-20260101T000000Z.tar.age.tmp", ".open-s3-for-q-state-99991231T235959Z.tar.age.tmp"
	for _, tmp := range []string{killed, newer} {
		if err := os.WriteFile(filepath.Join(b.Folder, tmp), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(t, b.Folder), []string{newer, name}; !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// A backup that fails leaves nothing in the folder.
func TestFailedBackupLeavesNoFile(t *testing.T) {
	_, b := setup(t)
	if _, err := Write(filepath.Join(t.TempDir(), "missing"), b); err == nil {
		t.Fatal("Write of a missing state directory returned nil")
	}
	if got := names(t, b.Folder); len(got) != 0 {
		t.Errorf("folder holds %q after a failed backup, want nothing", got)
	}
}

// A state directory that is a link, as after a move to another volume, is backed up like the
// directory it leads to. WalkDir does not follow a link it starts at.
func TestBackupFollowsALinkToTheStateDirectory(t *testing.T) {
	stateDir, b := setup(t)
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(stateDir, link); err != nil {
		t.Fatal(err)
	}
	name, err := Write(link, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := open(t, filepath.Join(b.Folder, name), password)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"registry.json", "root-key.env", "tls/", "tls/cert.pem", "tls/key.pem"}
	if list := slices.Sorted(maps.Keys(got)); !slices.Equal(list, want) {
		t.Errorf("backup holds %q, want %q", list, want)
	}
}

// A backup without the registry restores nothing, so it is not written, and no older one is
// deleted to make room for it.
func TestBackupWithoutTheRegistryFails(t *testing.T) {
	stateDir, b := setup(t)
	b.Keep = 1
	old := "open-s3-for-q-state-20260101T000000Z.tar.age"
	if err := os.WriteFile(filepath.Join(b.Folder, old), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(stateDir, "registry.json")); err != nil {
		t.Fatal(err)
	}
	if name, err := Write(stateDir, b); err == nil || name != "" {
		t.Errorf("Write = %q, %v; want no name and an error", name, err)
	}
	if got, want := names(t, b.Folder), []string{old}; !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// The service writes as root in a share's folder, where a NAS user can plant a link at the
// next temp file's name: the backup must not write through it.
func TestBackupDoesNotWriteThroughALinkAtItsTempName(t *testing.T) {
	stateDir, b := setup(t)
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := range 5 {
		name := ".open-s3-for-q-state-" + now.Add(time.Duration(i)*time.Second).Format("20060102T150405Z") + ".tar.age.tmp"
		if err := os.Symlink(victim, filepath.Join(b.Folder, name)); err != nil {
			t.Fatal(err)
		}
	}
	if name, err := Write(stateDir, b); err == nil {
		t.Errorf("Write with a link at its temp name = %q, nil; want an error", name)
	}
	info, err := os.Stat(victim)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "precious" || info.Mode().Perm() != 0o600 {
		t.Errorf("link target holds %d bytes with mode %o, want %q with mode 600", len(data), info.Mode().Perm(), "precious")
	}
}

// A backup dated later than now, left from a time the clock ran ahead, does not make the
// prune delete the backup just written.
func TestBackupKeepsTheNewFileWhenALaterOneExists(t *testing.T) {
	stateDir, b := setup(t)
	b.Keep = 1
	later := "open-s3-for-q-state-99991231T235959Z.tar.age"
	if err := os.WriteFile(filepath.Join(b.Folder, later), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(t, b.Folder), []string{name}; !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// A Keep below 1, from a registry.json edited by hand, still keeps the backup just written.
func TestBackupKeepsTheNewFileWhenKeepIsZero(t *testing.T) {
	stateDir, b := setup(t)
	b.Keep = 0
	name, err := Write(stateDir, b)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(t, b.Folder), []string{name}; !slices.Equal(got, want) {
		t.Errorf("folder holds %q, want %q", got, want)
	}
}

// A backup already in place when the folder cannot be synced is still reported by name, so the
// caller counts it as written and does not ask for another one.
func TestBackupNamesTheFileWhenTheFolderSyncFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a folder it cannot read")
	}
	stateDir, b := setup(t)
	// Write and search, but not read: the backup is made and renamed, the folder cannot be opened to sync it.
	if err := os.Chmod(b.Folder, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(b.Folder, 0o700) })
	name, err := Write(stateDir, b)
	if err == nil || name == "" {
		t.Fatalf("Write = %q, %v; want the name and an error", name, err)
	}
	if _, err := os.Stat(filepath.Join(b.Folder, name)); err != nil {
		t.Error(err)
	}
}
