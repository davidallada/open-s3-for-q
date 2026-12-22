package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoverInterrupted(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	// path -> "" for a directory, anything else for file content
	tree := map[string]string{
		"stray-file":                     "x",
		"empty-bucket":                   "",
		"b/object":                       "keep",
		"b/dir/.sgwtmp-lookalike":        "keep",
		"b/.sgwtmp/abc.123":              "orphaned object temp",
		"b/.sgwtmp/multipart/k1/def.456": "orphaned part temp",
		"b/.sgwtmp/multipart/k1/up1.etag-2.inprogress/1":      "part",
		"b/.sgwtmp/multipart/k1/up2/1":                        "part of an untouched upload",
		"b/.sgwtmp/multipart/k1/up4.aborting/1":               "part of an aborted upload",
		"b/.sgwtmp/multipart/k3/up5.aborting/1":               "part of the key's only upload",
		"linked/.sgwtmp/ghi.789":                              "orphaned object temp",
		"linked/.sgwtmp/multipart/k2/up3.etag-1.inprogress/1": "part",
	}
	for path, content := range tree {
		full := filepath.Join(root, path)
		if content == "" {
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The second run of each finds nothing to do and must not fail.
	for _, bucket := range []string{"b", "linked", "empty-bucket", "b", "linked"} {
		if err := new(Gateway).recoverInterrupted(bucket, filepath.Join(root, bucket)); err != nil {
			t.Fatalf("%s: %v", bucket, err)
		}
	}

	for path, want := range map[string]bool{
		"stray-file":                     true,
		"b/object":                       true,
		"b/dir/.sgwtmp-lookalike":        true,
		"b/.sgwtmp/abc.123":              false,
		"b/.sgwtmp/multipart/k1/def.456": false,
		"b/.sgwtmp/multipart/k1/up1.etag-2.inprogress": false,
		"b/.sgwtmp/multipart/k1/up1/1":                 true,
		"b/.sgwtmp/multipart/k1/up2/1":                 true,
		"b/.sgwtmp/multipart/k1/up4.aborting":          false,
		"b/.sgwtmp/multipart/k3/up5.aborting":          false,
		"linked/.sgwtmp/ghi.789":                       false,
		"linked/.sgwtmp/multipart/k2/up3/1":            true,
	} {
		_, err := os.Stat(filepath.Join(root, path))
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v, want %v", path, got, want)
		}
	}
}

// A bucket can close and open again while requests that began before are under way. Their files stay
// as they are, and what an interrupted Complete left is still repaired.
func TestRecoverInterruptedLeavesTheFilesOfWritesUnderWay(t *testing.T) {
	folder := t.TempDir()
	multipart := filepath.Join(folder, ".sgwtmp", "multipart", "k")
	for _, d := range []string{"up1.etag-1.inprogress", "up2.etag-1.inprogress"} {
		if err := os.MkdirAll(filepath.Join(multipart, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	temps := []string{filepath.Join(folder, ".sgwtmp", "abc.123"), filepath.Join(multipart, "def.456")}
	for _, f := range temps {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }

	g := &Gateway{writes: map[write]int{}}
	ended := g.begin(write{bucket: "b"})
	completed := g.begin(write{"b", "up1"})
	if err := g.recoverInterrupted("b", folder); err != nil {
		t.Fatal(err)
	}
	if !exists(temps[0]) || !exists(temps[1]) {
		t.Error("the temp files of a write under way were removed")
	}
	if !exists(filepath.Join(multipart, "up1.etag-1.inprogress")) {
		t.Error("an upload was taken from the Complete that assembles it")
	}
	if !exists(filepath.Join(multipart, "up2")) {
		t.Error("an upload that no Complete holds was not restored")
	}

	completed()
	ended()
	if err := g.recoverInterrupted("b", folder); err != nil {
		t.Fatal(err)
	}
	if exists(temps[0]) || exists(temps[1]) || !exists(filepath.Join(multipart, "up1")) {
		t.Error("with no write under way, the leftovers were not repaired")
	}
}

func TestRecoverInterruptedRefusesToOverwrite(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"b/.sgwtmp/multipart/k/up1", "b/.sgwtmp/multipart/k/up1.etag-1.inprogress"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := new(Gateway).recoverInterrupted("b", filepath.Join(root, "b")); err == nil {
		t.Fatal("recoverInterrupted returned nil, want an error when both names exist")
	}
}

// A folder that is away must be an error, so that its bucket stays closed
// and is repaired when the folder is back.
func TestRecoverInterruptedRefusesAMissingFolder(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"missing", "file"} {
		if err := new(Gateway).recoverInterrupted(name, filepath.Join(root, name)); err == nil {
			t.Errorf("recoverInterrupted(%s) returned nil, want an error", name)
		}
	}
}

// The owner reads a failed repair as the reason the bucket is closed, so it names the folder.
func TestRecoverInterruptedNamesTheFolderItCouldNotRepair(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without read permission")
	}
	folder := filepath.Join(t.TempDir(), "b")
	staging := filepath.Join(folder, ".sgwtmp")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staging, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(staging, 0o755) })
	err := new(Gateway).recoverInterrupted("b", folder)
	if err == nil || !strings.Contains(err.Error(), "its folder "+folder+" could not be repaired") {
		t.Errorf("recoverInterrupted = %v, want an error that names %s", err, folder)
	}
}

// A user who can write to a bucket's folder over SMB or NFS can make the
// staging directory a link. Recovery runs as root and deletes files, so it
// must never follow one.
func TestRecoveryDoesNotFollowLinks(t *testing.T) {
	for _, linked := range []string{".sgwtmp", ".sgwtmp/multipart", ".sgwtmp/multipart/somekey"} {
		t.Run(linked, func(t *testing.T) {
			root, share, victim := t.TempDir(), t.TempDir(), t.TempDir()
			precious := filepath.Join(victim, "precious.db")
			if err := os.WriteFile(precious, []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
			bucket := filepath.Join(share, "b")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(bucket, linked)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, filepath.Join(bucket, linked)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(bucket, filepath.Join(root, "b")); err != nil {
				t.Fatal(err)
			}
			if err := new(Gateway).recoverInterrupted("b", filepath.Join(root, "b")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(precious); err != nil {
				t.Fatalf("recovery deleted a file outside the bucket: %v", err)
			}
		})
	}
}

// A link where recovery expects a directory, in the staging area, must not let
// it remove or rename anything outside the bucket: neither a key directory nor
// an interrupted upload that is a link to a folder elsewhere.
func TestRecoveryLeavesLinkTargetsOutsideTheBucket(t *testing.T) {
	bucket, outside := t.TempDir(), t.TempDir()
	for _, d := range []string{"up9.etag-1.inprogress", ".sgwtmp/multipart/k/up8.etag-1.inprogress"} {
		if err := os.MkdirAll(filepath.Join(outside, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "temp.123"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	multipart := filepath.Join(bucket, ".sgwtmp/multipart")
	if err := os.MkdirAll(filepath.Join(multipart, "k"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(multipart, "linked-key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, ".sgwtmp/multipart/k/up8.etag-1.inprogress"), filepath.Join(multipart, "k", "up7.etag-1.inprogress")); err != nil {
		t.Fatal(err)
	}

	if err := new(Gateway).recoverInterrupted("b", bucket); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"temp.123", "up9.etag-1.inprogress", ".sgwtmp/multipart/k/up8.etag-1.inprogress"} {
		if _, err := os.Lstat(filepath.Join(outside, path)); err != nil {
			t.Errorf("recovery removed or renamed %s outside the bucket: %v", path, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(multipart, "k", "up7")); err == nil {
		t.Error("recovery restored an upload that is a link out of the bucket")
	}
}
