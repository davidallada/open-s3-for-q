// Package platform is the only code that knows what machine the app runs on.
// Everything else asks through the Platform interface and is tested with Fake,
// except ServedByOtherS3App, which reads an extended attribute and is tested
// with real ones.
package platform

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
)

// ErrUserNotFound means the name does not resolve to a user on this machine.
var ErrUserNotFound = errors.New("user not found")

// User is a NAS user as the filesystem sees it.
type User struct {
	Name string
	UID  int
	GID  int // primary group
}

// Share is a shared folder of the NAS.
type Share struct {
	Name string // as the NAS shows it
	Path string // absolute path to use for it
}

// Platform is what the app needs from the NAS. It grows one method at a time,
// with the feature that first calls it.
type Platform interface {
	// LookupUser resolves a user name. It returns ErrUserNotFound for a name
	// that does not resolve, and any other error when the lookup itself failed.
	LookupUser(ctx context.Context, name string) (User, error)

	// AdminSession reports whether sid is the session ID of a NAS
	// administrator who is logged in to the NAS's own web interface. An
	// unknown session or a non-administrator is false with a nil error; an
	// error means the check itself could not be made.
	AdminSession(ctx context.Context, sid string) (bool, error)

	// ReservedDirs names the directories the NAS itself keeps in a share.
	// They are not objects: a bucket never lists them and no key goes through them.
	ReservedDirs() []string

	// WritableOverNFS reports whether NFS clients can write in dir, a real
	// path. Such a client can make a symlink there, and the S3 backend
	// follows symlinks with the service's rights, so the link could reach outside the bucket.
	WritableOverNFS(dir string) (bool, error)

	// Shares returns the NAS's shared folders, sorted by name.
	Shares(ctx context.Context) ([]Share, error)

	// Accounts returns the names of the NAS's user accounts, sorted.
	Accounts(ctx context.Context) ([]string, error)

	// LANAddress returns the NAS's IPv4 address on its network, the one S3
	// clients connect to, or an error when it has none.
	LANAddress() (string, error)
}

// Fake is an in-memory Platform for tests. The zero value has no users.
type Fake struct {
	Reserved      []string // what ReservedDirs returns; set before use
	NFS           []string // the directories WritableOverNFS says yes to; set before use
	AdminSessions []string // the session IDs AdminSession says yes to; set before use
	ShareList     []Share  // what Shares returns; set before use
	LAN           string   // what LANAddress returns; empty means it has none

	mu    sync.Mutex
	users map[string]User
}

// ReservedDirs implements Platform.
func (f *Fake) ReservedDirs() []string { return f.Reserved }

// WritableOverNFS implements Platform.
func (f *Fake) WritableOverNFS(dir string) (bool, error) { return slices.Contains(f.NFS, dir), nil }

// AdminSession implements Platform.
func (f *Fake) AdminSession(_ context.Context, sid string) (bool, error) {
	return slices.Contains(f.AdminSessions, sid), nil
}

// Shares implements Platform.
func (f *Fake) Shares(context.Context) ([]Share, error) { return f.ShareList, nil }

// Accounts implements Platform: the users set with SetUser.
func (f *Fake) Accounts(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.users)), nil
}

// LANAddress implements Platform.
func (f *Fake) LANAddress() (string, error) {
	if f.LAN == "" {
		return "", errors.New("no network address")
	}
	return f.LAN, nil
}

// SetUser adds or replaces a user.
func (f *Fake) SetUser(u User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users == nil {
		f.users = map[string]User{}
	}
	f.users[u.Name] = u
}

// RemoveUser deletes a user, as an administrator would on the NAS.
func (f *Fake) RemoveUser(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.users, name)
}

// LookupUser implements Platform.
func (f *Fake) LookupUser(_ context.Context, name string) (User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[name]
	if !ok {
		return User{}, ErrUserNotFound
	}
	return u, nil
}
