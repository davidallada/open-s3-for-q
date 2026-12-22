// Package gateway is the S3 side of the app's state: it makes the file
// backend serve the registered buckets from their shares, to the users on
// their spaces' access lists, and repairs what a kill left behind.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/backend/meta"
	"github.com/versity/versitygw/backend/posix"
	"github.com/versity/versitygw/s3err"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// Gateway is the file backend over the bucket links in the state directory.
// A bucket is served while its link is there.
type Gateway struct {
	linkDir  string
	adminKey string
	be       *posix.Posix
	event    func(string)

	mu     sync.Mutex
	open   map[string]string   // bucket name -> its folder, for every linked bucket
	keys   map[string][]string // bucket name -> the access keys its policy names
	closed map[string]string   // bucket name -> why it is not served
	stuck  map[string]bool     // bucket name -> still linked to a folder the registry no longer gives it

	writesMu sync.Mutex // not mu: Apply holds that one while it works on the disk
	writes   map[write]int
}

// Open opens the backend with no bucket served yet. adminKey is the
// administrator's access key, the owner of every bucket; reservedDirs are the
// NAS's own directories in a share; event is told, in one sentence, each time a
// bucket stops being served and when it is served again. Call Apply before serving.
func Open(stateDir, adminKey string, reservedDirs []string, event func(string)) (*Gateway, error) {
	// The backend serves a directory of our own that holds one link per bucket (bucketlinks).
	linkDir := filepath.Join(stateDir, "buckets")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		return nil, err
	}
	// Links of an earlier run go: a bucket is linked only after its repair (Apply).
	entries, err := os.ReadDir(linkDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink == 0 {
			continue // the backend's own files
		}
		if err := os.Remove(filepath.Join(linkDir, e.Name())); err != nil {
			return nil, err
		}
	}

	// Only root can give a file to another user. The NAS service runs as root. Anywhere else
	// (development, tests) chown would make every write fail, the administrator's included,
	// so it is off and says so.
	asRoot := os.Geteuid() == 0
	if !asRoot {
		slog.Warn("not running as root: files will not belong to the NAS user who writes them", slog.Int("uid", os.Geteuid()))
	}
	be, err := posix.New(linkDir, meta.XattrMeta{}, posix.PosixOpts{
		BucketLinks: true,
		// QNAP's ZFS opens O_TMPFILE files but refuses xattrs (ENODATA) and linkat (EXDEV) on them,
		// and versitygw does not detect that (docs/nas-platform.md, versitygw issue 2652).
		ForceNoTmpFile: true,
		// Zero refuses every CopyObject and UploadPartCopy. 5 GiB is the stock command's default
		// and the S3 limit for one copy; a ranged UploadPartCopy is checked by its range.
		CopyObjectThreshold: 5 << 30,
		// New files and directories belong to the NAS user who wrote them (requirement R7).
		ChownUID: asRoot,
		ChownGID: asRoot,
		// An upload is answered only once it is on disk; on a NAS the cost was within run-to-run
		// noise (measured before public release).
		Fsync: true,
		// The ETag is made from the checksum every write computes anyway ("CRC64NVME-<base64>"), not from an
		// MD5 of its own: MD5 was half the CPU of a write (53% of a 1 GiB PutObject, profiled 2026-11-29).
		DataIntegrityEtag: true,
		// The NAS's own directories in a share are not objects.
		ExcludeDirs: reservedDirs,
	})
	if err != nil {
		return nil, fmt.Errorf("open posix backend on %s: %w", linkDir, err)
	}
	return &Gateway{linkDir: linkDir, adminKey: adminKey, be: be, event: event, open: map[string]string{}, writes: map[write]int{}}, nil
}

// Backend is what the S3 server serves.
func (g *Gateway) Backend() backend.Backend { return registeredBucketsOnly{g.be, g} }

// Apply brings the served buckets, and each one's owner and policy, in line
// with the registry's state. It reads the state itself, once it has the lock:
// a state handed in could be older than one another caller already applied.
// It runs at start, after every change to the registry, and again
// while a bucket is closed. A bucket that is not served yet is repaired
// (recoverInterrupted) before it is linked. A bucket that cannot be served is
// closed; ClosedBuckets names them all, and Closed names them and every bucket
// that should be gone or moved and is still served. The error names only the
// buckets this call closed, or a bucket that should be gone and is still served.
func (g *Gateway) Apply(ctx context.Context, current func() registry.State) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := current()
	closed := map[string]string{}
	want := map[string]string{}
	for _, b := range state.Buckets {
		space, ok := state.Space(b.Space)
		if !ok {
			closed[b.Name] = fmt.Sprintf("its space %q is not in the registry", b.Space)
			continue
		}
		want[b.Name] = filepath.Join(space.Path, b.Dir)
	}
	unlink := func(name string) error {
		// A link that something else removed is gone all the same: kept as open, its bucket would never be linked again.
		if err := os.Remove(filepath.Join(g.linkDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		delete(g.open, name)
		return nil
	}
	// A bucket that should be gone and is still served is reported; it keeps what it had, and the others go on.
	var errs []error
	stuck := map[string]bool{}
	for name, folder := range g.open {
		if want[name] == folder {
			continue
		}
		if err := unlink(name); err != nil {
			errs = append(errs, fmt.Errorf("bucket %s could not be stopped: %w", name, err))
			stuck[name] = true
		}
	}
	for name, folder := range want {
		if g.open[name] == folder || stuck[name] {
			continue
		}
		if err := g.recoverInterrupted(name, folder); err != nil {
			closed[name] = err.Error()
			continue
		}
		if err := os.Symlink(folder, filepath.Join(g.linkDir, name)); err != nil {
			closed[name] = err.Error()
			continue
		}
		g.open[name] = folder
	}
	keys := map[string][]string{}
	for _, b := range state.Buckets {
		if _, ok := g.open[b.Name]; !ok {
			continue
		}
		if stuck[b.Name] { // still linked to its old folder: not the one this access is for
			keys[b.Name] = g.keys[b.Name]
			continue
		}
		// Owner and policy are xattrs on the folder, so they outlive us: served without the
		// wanted ones, the folder would have whatever access an earlier run gave. So it is closed.
		principals, err := setAccess(ctx, g.be, state, b, g.adminKey)
		if err != nil {
			closed[b.Name] = err.Error()
			if ferr := checkFolder(g.open[b.Name]); ferr != nil {
				// Its folder went away while it was served: recoverInterrupted checks only a bucket not served yet.
				closed[b.Name] = ferr.Error()
			} else if s3e, ok := errors.AsType[s3err.S3Error](err); ok {
				// The owner reads this, and a versitygw error prints itself as XML.
				closed[b.Name] = strings.Replace(closed[b.Name], s3e.Error(), strings.TrimSuffix(s3e.BaseError().Description, "."), 1)
			}
			if uerr := unlink(b.Name); uerr != nil {
				closed[b.Name] += "; and it could not be stopped: " + uerr.Error()
			}
			continue
		}
		keys[b.Name] = principals
	}
	g.keys = keys

	for _, name := range slices.Sorted(maps.Keys(closed)) {
		if g.closed[name] != closed[name] {
			g.event(fmt.Sprintf("Bucket %s is not served: %s.", name, closed[name]))
		}
		if _, was := g.closed[name]; !was {
			errs = append(errs, fmt.Errorf("bucket %s is not served: %s", name, closed[name]))
		}
	}
	for name := range g.closed {
		// One that is not open now was removed from the registry.
		_, open := g.open[name]
		if _, still := closed[name]; open && !still {
			g.event(fmt.Sprintf("Bucket %s is served again.", name))
		}
	}
	g.closed = closed
	g.stuck = stuck
	return errors.Join(errs...)
}

// Closed names each registered bucket that is not served, and why, and each
// bucket still served from a folder the registry no longer gives it; nil when
// the served buckets are the registry's.
func (g *Gateway) Closed() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(g.closed)) {
		errs = append(errs, fmt.Errorf("bucket %s is not served: %s", name, g.closed[name]))
	}
	for _, name := range slices.Sorted(maps.Keys(g.stuck)) {
		errs = append(errs, fmt.Errorf("bucket %s could not be stopped: it is still served from %s", name, g.open[name]))
	}
	return errors.Join(errs...)
}

// ClosedBuckets maps each registered bucket that is not served to why.
func (g *Gateway) ClosedBuckets() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.closed)
}
