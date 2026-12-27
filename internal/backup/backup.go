// Package backup writes the app's state directory, encrypted with age, into a
// folder on a share, from where the owner copies it off the NAS.
package backup

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// pattern matches the names of finished backups; nothing else in the folder is
// pruned but the hidden temp files of backups that never finished.
const pattern = "open-s3-for-q-state-*.tar.age"

// WorkFactor is scrypt's work factor (log2) for the password; 0 is age's default, about a second.
// A variable so tests can lower it: under the race detector the default takes about 6 s.
var WorkFactor int

// Write writes one backup of stateDir into b.Folder, then deletes the older backups
// there that outdated names, and the temp files of older backups that never finished. Its caller runs one
// Write at a time. It returns the new file's name; a name with an error means
// the backup was written but older ones were not deleted.
//
// The backup is a tar of the state directory's files and folders, without the
// gateway's bucket links (buckets/) and registry.WriteFile's temp files,
// encrypted with b.Password. stateDir may be a link to the directory. A backup
// that would hold no registry.json fails, before anything is renamed or deleted. It is readable by all (mode 0644): it is ciphertext,
// and the account that copies the share off the NAS must read it.
func Write(stateDir string, b registry.Backup) (string, error) {
	// WalkDir does not follow a link it starts at, and would find nothing to back up.
	stateDir, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return "", err
	}
	rcpt, err := age.NewScryptRecipient(b.Password)
	if err != nil {
		return "", err
	}
	if WorkFactor != 0 {
		rcpt.SetWorkFactor(WorkFactor)
	}
	name := strings.Replace(pattern, "*", time.Now().UTC().Format("20060102T150405Z"), 1)
	// O_EXCL: we run as root in a folder NAS users can write to, and it follows no link planted at this name.
	tmp, err := os.OpenFile(filepath.Join(b.Folder, "."+name+".tmp"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	enc, err := age.Encrypt(tmp, rcpt)
	if err != nil {
		tmp.Close()
		return "", err
	}
	tw := tar.NewWriter(enc)
	hasRegistry := false
	err = filepath.WalkDir(stateDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stateDir, path)
		switch {
		case err != nil:
			return err
		case rel == ".":
			return nil
		case rel == "buckets" && d.IsDir():
			return fs.SkipDir // links into the shares, made again at every start
		case strings.Contains(d.Name(), ".tmp-"):
			return nil // a registry.WriteFile in progress, or left by a crash
		case !d.IsDir() && !d.Type().IsRegular():
			return nil // a link is not followed out of the state directory
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		// The service runs as root, so the state is root's; `sudo tar -x -p` gives it back to root.
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if info.IsDir() {
			hdr.Name += "/"
			return tw.WriteHeader(hdr)
		}
		hasRegistry = hasRegistry || hdr.Name == "registry.json"
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		// The length at the open: activity.jsonl may grow meanwhile, and the header said this much.
		_, err = io.CopyN(tw, f, info.Size())
		return err
	})
	if err == nil && !hasRegistry {
		err = fmt.Errorf("the state folder %s holds no registry.json, so no backup was written", stateDir)
	}
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = enc.Close()
	}
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(b.Folder, name)); err != nil {
		return "", err
	}
	// Without this a power cut can lose the rename, and the prune below the older backups.
	dir, err := os.Open(b.Folder)
	if err != nil {
		return name, fmt.Errorf("the folder could not be synced, so older backups were not deleted: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return name, fmt.Errorf("the folder could not be synced, so older backups were not deleted: %w", err)
	}

	entries, err := os.ReadDir(b.Folder) // sorted by name, so oldest first
	if err != nil {
		return name, fmt.Errorf("older backups could not be listed: %w", err)
	}
	var backups, leftovers []string
	for _, e := range entries {
		finished, _ := filepath.Match(pattern, e.Name())
		temp, _ := filepath.Match("."+pattern+".tmp", e.Name())
		switch {
		case !e.Type().IsRegular():
		case finished && e.Name() != name: // never the one just written, though a clock that ran ahead named others later
			backups = append(backups, e.Name())
		// A backup killed midway. Writes run one at a time, so none older than this one is still being written.
		case temp && e.Name() < "."+name:
			leftovers = append(leftovers, e.Name())
		}
	}
	for _, old := range append(leftovers, outdated(name, backups, b.Keep)...) {
		if err := os.Remove(filepath.Join(b.Folder, old)); err != nil {
			return name, fmt.Errorf("older backups could not be deleted: %w", err)
		}
	}
	return name, nil
}

// outdated returns which of the other backups, oldest first, to delete once name is written. The
// newest keep stay, counting name, and so does the last one of each of the newest keep days with a
// backup (UTC), counting name's day, so that many changes in one day do not push out the days before
// it. Only the names count, not the clock. A keep below 1, from a registry.json edited by hand, is 1.
func outdated(name string, others []string, keep int) []string {
	keep = max(keep, 1)
	day := func(name string) string { d, _, _ := strings.Cut(name, "T"); return d }
	days := map[string]bool{day(name): true}
	var old []string
	for i, other := range slices.Backward(others) {
		lastOfDay := !days[day(other)]
		days[day(other)] = true
		if len(others)-i < keep || lastOfDay && len(days) <= keep {
			continue
		}
		old = append(old, other)
	}
	return old
}
