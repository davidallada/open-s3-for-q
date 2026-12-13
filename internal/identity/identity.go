// Package identity tells the S3 gateway who an access key belongs to: a NAS
// user, with that user's uid and gid.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"sync"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
	"github.com/versity/versitygw/auth"
)

// errManagedElsewhere answers versitygw's own account administration, which
// is not served: keys are created in this app and users on the NAS.
var errManagedElsewhere = errors.New("accounts are managed by Open S3 for Q, not through this API")

// Service implements versitygw's auth.IAMService. The gateway calls it on
// every request and does not cache the answer.
type Service struct {
	keys  *registry.Registry
	users platform.Platform

	usedPath string

	mu    sync.Mutex
	used  map[string]time.Time // access key -> when a request last named it, to the minute
	dirty bool                 // used changed since it was saved
}

var _ auth.IAMService = (*Service)(nil)

// lookupTimeout is a variable so a test can shorten it.
var lookupTimeout = 5 * time.Second

// New returns the service. usedPath is the file that keeps when each key was
// last used; a missing one is a first start, and an unreadable one loses only
// those times.
func New(keys *registry.Registry, users platform.Platform, usedPath string) *Service {
	s := &Service{keys: keys, users: users, usedPath: usedPath}
	data, err := os.ReadFile(usedPath)
	if err == nil {
		err = json.Unmarshal(data, &s.used)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("last-used times unreadable; starting without them", slog.String("path", usedPath), slog.Any("err", err))
	}
	if err != nil || s.used == nil {
		s.used = map[string]time.Time{}
	}
	return s
}

// LastUsed returns when each key was last used, to the minute.
func (s *Service) LastUsed() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.used)
}

// Save writes the times to their file when one changed since the last save,
// without those of keys that are gone.
func (s *Service) Save() {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	maps.DeleteFunc(s.used, func(access string, _ time.Time) bool { _, ok := s.keys.Key(access); return !ok })
	data, _ := json.Marshal(s.used) // strings and times always encode
	s.dirty = false
	s.mu.Unlock()
	// Written outside the lock: every S3 request takes it.
	if err := registry.WriteFile(s.usedPath, data); err != nil {
		slog.Warn("last-used times not saved", slog.Any("err", err))
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
	}
}

// GetUserAccount returns the account for an access key. A key that is unknown or
// turned off, or whose NAS user no longer exists, is auth.ErrNoSuchUser, unwrapped: the
// gateway compares with == and turns only that into InvalidAccessKeyId.
//
// The gateway calls it to authenticate a request, before it checks the
// signature, so the key counts as used even when the signature then fails:
// "used" means a client last presented it, which is what tells an
// administrator a client still has the key.
func (s *Service) GetUserAccount(access string) (auth.Account, error) {
	key, ok := s.keys.Key(access)
	if !ok {
		return auth.Account{}, auth.ErrNoSuchUser
	}
	s.mu.Lock()
	if now := time.Now().Truncate(time.Minute); !s.used[access].Equal(now) {
		s.used[access], s.dirty = now, true
	}
	s.mu.Unlock()
	if key.Off {
		return auth.Account{}, auth.ErrNoSuchUser
	}
	return s.account(key)
}

func (s *Service) account(key registry.Key) (auth.Account, error) {
	// The interface gives no context. The lookup is a short local command, but for a domain user
	// it can wait on a directory server; a request must not wait with it without end.
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	user, err := s.users.LookupUser(ctx, key.User)
	if errors.Is(err, platform.ErrUserNotFound) {
		return auth.Account{}, auth.ErrNoSuchUser
	}
	if err != nil {
		return auth.Account{}, err
	}
	// versitygw refuses CreateBucket for role "user" before the backend runs; "userplus" only moves
	// that decision to our backend, which refuses every name but a registered bucket the key may use.
	return auth.Account{
		Access:  key.AccessKey,
		Secret:  key.SecretKey,
		Role:    auth.RoleUserPlus,
		UserID:  user.UID,
		GroupID: user.GID,
	}, nil
}

// ResolveAccounts returns the access keys in the list that have no account.
// The gateway uses it to validate the principals of a bucket policy, which
// is not a use of the keys.
func (s *Service) ResolveAccounts(accessKeyIDs []string) ([]string, error) {
	var missing []string
	for _, id := range accessKeyIDs {
		err := auth.ErrNoSuchUser
		if key, ok := s.keys.Key(id); ok {
			_, err = s.account(key)
		}
		if errors.Is(err, auth.ErrNoSuchUser) {
			missing = append(missing, id)
		} else if err != nil {
			return nil, err
		}
	}
	return missing, nil
}

func (s *Service) CreateAccount(auth.Account) error { return errManagedElsewhere }

func (s *Service) UpdateUserAccount(string, auth.MutableProps) error { return errManagedElsewhere }

func (s *Service) DeleteUserAccount(string) error { return errManagedElsewhere }

func (s *Service) ListUserAccounts() ([]auth.Account, error) { return nil, errManagedElsewhere }

func (s *Service) Shutdown() error { return nil }
