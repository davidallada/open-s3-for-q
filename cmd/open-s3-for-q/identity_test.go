package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/platform"
)

// R6: a key of an existing NAS user works, and stops working when the user is removed.
func TestKeyWorksWhileItsUserExists(t *testing.T) {
	s := newSite(t)
	s.addBucket("shared", "alice")
	key := s.addUser(localUser("alice"))
	alice := s.start().client(key.AccessKey, key.SecretKey)

	if err := put(t, alice, "shared", "while-she-exists"); err != nil {
		t.Fatalf("PutObject with alice's key: %v", err)
	}
	s.nas.RemoveUser("alice")
	wantCode(t, put(t, alice, "shared", "after-removal"), "InvalidAccessKeyId")
}

// R7: files and directories written over S3 belong to the NAS user.
// Only root may give a file away, so CI runs this test under sudo.
func TestNewFilesBelongToTheUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown to another user")
	}
	const uid, gid = 54321, 54322
	s := newSite(t)
	folder := s.addBucket("shared", "alice")
	key := s.addUser(platform.User{Name: "alice", UID: uid, GID: gid})
	alice := s.start().client(key.AccessKey, key.SecretKey)

	if err := put(t, alice, "shared", "dir/object"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"dir", "dir/object"} {
		info, err := os.Stat(filepath.Join(folder, path))
		if err != nil {
			t.Fatal(err)
		}
		if st := info.Sys().(*syscall.Stat_t); st.Uid != uid || st.Gid != gid {
			t.Errorf("%s is owned by %d:%d, want %d:%d", path, st.Uid, st.Gid, uid, gid)
		}
	}
}
