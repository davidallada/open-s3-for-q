package gateway

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/backend/meta"
	"github.com/versity/versitygw/backend/posix"
)

// These mirror unexported constants in backend/posix/posix.go (v1.12.1-0.20261222183717-6f58b3727b49); check them at every bump.
const (
	// inProgressSuffix ends the name versitygw gives an upload directory while
	// CompleteMultipartUpload assembles it: <uploadId>.<etag>.inprogress.
	inProgressSuffix = ".inprogress"
	// abortingSuffix ends the name versitygw gives an upload directory while
	// AbortMultipartUpload deletes it: <uploadId>.aborting.
	abortingSuffix = ".aborting"
	// objectNameAttr, on the key directory that holds an object's uploads
	// (.sgwtmp/multipart/<sha256 of key>), holds the object's key.
	objectNameAttr = "objname"
	// multipartAttr, on an object made by a multipart upload, holds the upload's ID.
	multipartAttr = "mp-metadata"
)

// recoverInterrupted undoes what a kill during a write leaves in a bucket's
// folder. It must run while the bucket is not served, so that no request
// starts on these files. One that began before the bucket was closed can still
// be under way, and finishes once the bucket is open again: its files are left
// alone. An error means the folder is away or could not be repaired, and the
// bucket must stay closed.
//
// A kill during CompleteMultipartUpload leaves the upload directory under its
// in-progress name. versitygw then hides the upload and answers a retried
// Complete with 200 although the object does not exist (versitygw issue 2542).
// Renaming the directory back makes the retry assemble the object. If the
// kill came after the object was published, the directory is removed instead:
// restored, it would let a retry write the old bytes over a newer object.
//
// It also removes temp files of writes that never finished, which nothing else
// would ever delete, and what is left of uploads that were being aborted:
// versitygw hides those, and deletes one only when its abort is sent again.
//
// It runs as root and deletes, in folders that NAS users can write to over
// SMB or NFS. So inside the folder it follows no link it finds: a staging
// directory that is one is left alone. Every delete and rename goes through an
// os.Root on the folder, so a link swapped in meanwhile cannot lead outside it.
func (g *Gateway) recoverInterrupted(name, folder string) (err error) {
	if err := checkFolder(folder); err != nil {
		return err
	}
	// The owner reads this as why the bucket is closed, and an os.Root error names only a path inside the folder.
	defer func() {
		if err != nil {
			err = fmt.Errorf("its folder %s could not be repaired after an interrupted write: %w", folder, err)
		}
	}()
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp, multipart := posix.MetaTmpDir, posix.MetaTmpMultipartDir
	// A temp file does not say which request writes it, so all stay while there is one.
	orphaned := !g.underWay(write{bucket: name})
	if orphaned {
		if err := removeFiles(root, tmp); err != nil {
			return err
		}
	}
	if !isRealDir(root, tmp) || !isRealDir(root, multipart) {
		return nil // no staging yet, or staging that is a link
	}
	keys, err := fs.ReadDir(root.FS(), multipart)
	if err != nil {
		return err
	}
	for _, k := range keys {
		keyDir := filepath.Join(multipart, k.Name())
		if !k.IsDir() { // the entry's own type: a link is not a directory
			continue
		}
		if orphaned {
			if err := removeFiles(root, keyDir); err != nil {
				return err
			}
		}
		uploads, err := fs.ReadDir(root.FS(), keyDir)
		if err != nil {
			return err
		}
		for _, u := range uploads {
			if u.IsDir() && strings.HasSuffix(u.Name(), abortingSuffix) {
				if err := root.RemoveAll(filepath.Join(keyDir, u.Name())); err != nil {
					return err
				}
				slog.Info("removed the leftovers of an aborted multipart upload", slog.String("bucket", name), slog.String("upload_id", strings.TrimSuffix(u.Name(), abortingSuffix)))
				continue
			}
			if !u.IsDir() || !strings.HasSuffix(u.Name(), inProgressSuffix) {
				continue
			}
			uploadID, _, _ := strings.Cut(u.Name(), ".")
			if g.underWay(write{name, uploadID}) {
				continue
			}
			from, to := filepath.Join(keyDir, u.Name()), filepath.Join(keyDir, uploadID)
			if published(folder, filepath.Join(folder, keyDir), uploadID) {
				if err := root.RemoveAll(from); err != nil {
					return err
				}
				slog.Info("removed the leftovers of multipart upload: its object is there", slog.String("bucket", name), slog.String("upload_id", uploadID))
				continue
			}
			if _, err := root.Lstat(to); err == nil {
				return fmt.Errorf("cannot restore interrupted upload %s: %s already exists", filepath.Join(folder, from), filepath.Join(folder, to))
			}
			if err := root.Rename(from, to); err != nil {
				return err
			}
			slog.Info("restored interrupted multipart upload", slog.String("bucket", name), slog.String("upload_id", uploadID))
		}
	}
	return nil
}

// write is a kind of request that keeps files in a bucket's staging directory: any that writes an
// object or a part when uploadID is empty, and otherwise the Complete of that upload.
type write struct{ bucket, uploadID string }

// begin counts a request as under way until the returned function is called.
func (g *Gateway) begin(w write) (end func()) {
	g.writesMu.Lock()
	defer g.writesMu.Unlock()
	g.writes[w]++
	return func() {
		g.writesMu.Lock()
		defer g.writesMu.Unlock()
		if g.writes[w]--; g.writes[w] == 0 {
			delete(g.writes, w)
		}
	}
}

func (g *Gateway) underWay(w write) bool {
	g.writesMu.Lock()
	defer g.writesMu.Unlock()
	return g.writes[w] > 0
}

// checkFolder says, in plain words an administrator can read, why a bucket's
// folder cannot be served; nil when it can.
func checkFolder(folder string) error {
	info, err := os.Stat(folder)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("its folder %s is missing", folder)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is not a folder", folder)
	}
	return nil
}

// published reports whether the object of the upload in keyPath exists and
// was made by this upload. It is the check versitygw itself makes for a
// retried Complete. Anything it cannot read counts as not published, which
// keeps the upload.
func published(folder, keyPath, uploadID string) bool {
	key, err := meta.XattrMeta{}.RetrieveAttribute(nil, keyPath, "", objectNameAttr)
	if err != nil {
		return false
	}
	object := filepath.Join(folder, string(key))
	if info, err := os.Lstat(object); err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := meta.XattrMeta{}.RetrieveAttribute(nil, object, "", multipartAttr)
	if err != nil {
		return false
	}
	mp, err := backend.UnmarshalMpUploadMetadata(data, false)
	return err == nil && mp.UploadID == uploadID
}

// isRealDir reports whether path in root is a directory itself, not a link to one.
func isRealDir(root *os.Root, path string) bool {
	info, err := root.Lstat(path)
	return err == nil && info.IsDir()
}

// removeFiles deletes the regular files directly in dir, a path in root. A
// dir that is missing, or is a link, is left alone.
func removeFiles(root *os.Root, dir string) error {
	if !isRealDir(root, dir) {
		return nil
	}
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if err := root.Remove(path); err != nil {
			return err
		}
		slog.Info("removed orphaned temp file", slog.String("path", filepath.Join(root.Name(), path)))
	}
	return nil
}
