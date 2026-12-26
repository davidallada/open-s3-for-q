package identity

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
	"github.com/versity/versitygw/auth"
)

// brokenPlatform is a NAS whose user lookup fails. Identity calls nothing else, and the nil
// embedded interface panics if that changes.
type brokenPlatform struct{ platform.Platform }

func (brokenPlatform) LookupUser(context.Context, string) (platform.User, error) {
	return platform.User{}, errors.New("lookup failed")
}

// registryWithAlice makes a registry that holds one key of alice.
func registryWithAlice(t *testing.T) (*registry.Registry, registry.Key) {
	t.Helper()
	keys, err := registry.Open(filepath.Join(t.TempDir(), "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := keys.CreateKey("alice", "", registry.FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	return keys, key
}

func TestGetUserAccount(t *testing.T) {
	keys, aliceKey := registryWithAlice(t)
	goneKey, err := keys.CreateKey("removed-user", "", registry.FullAccess)
	if err != nil {
		t.Fatal(err)
	}
	users := &platform.Fake{}
	users.SetUser(platform.User{Name: "alice", UID: 1001, GID: 100})
	s := New(keys, users, "")

	got, err := s.GetUserAccount(aliceKey.AccessKey)
	want := auth.Account{Access: aliceKey.AccessKey, Secret: aliceKey.SecretKey, Role: auth.RoleUserPlus, UserID: 1001, GroupID: 100}
	if err != nil || got != want {
		t.Fatalf("GetUserAccount = %+v, %v; want the account of alice with her uid and gid", got, err)
	}

	// The gateway compares with ==, so the sentinel must come back unwrapped.
	for name, access := range map[string]string{"unknown key": "NOSUCHKEY", "key of a removed user": goneKey.AccessKey} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.GetUserAccount(access); err != auth.ErrNoSuchUser {
				t.Errorf("%s: err = %v, want exactly auth.ErrNoSuchUser", name, err)
			}
		})
	}

	users.RemoveUser("alice")
	if _, err := s.GetUserAccount(aliceKey.AccessKey); err != auth.ErrNoSuchUser {
		t.Errorf("after alice is removed: err = %v, want auth.ErrNoSuchUser", err)
	}

	// A lookup that fails is an error, not "no such user": the key must not be reported invalid.
	if _, err := New(keys, brokenPlatform{}, "").GetUserAccount(aliceKey.AccessKey); err == nil || err == auth.ErrNoSuchUser {
		t.Errorf("with a failing lookup: err = %v, want a different error", err)
	}
}

func TestResolveAccounts(t *testing.T) {
	keys, aliceKey := registryWithAlice(t)
	users := &platform.Fake{}
	users.SetUser(platform.User{Name: "alice", UID: 1001, GID: 100})

	missing, err := New(keys, users, "").ResolveAccounts([]string{aliceKey.AccessKey, "NOSUCHKEY"})
	if err != nil || !slices.Equal(missing, []string{"NOSUCHKEY"}) {
		t.Fatalf("ResolveAccounts = %v, %v; want only NOSUCHKEY reported missing", missing, err)
	}
}

// hungPlatform is a NAS whose user lookup never answers, like getent waiting on a dead directory server.
type hungPlatform struct{ brokenPlatform }

func (hungPlatform) LookupUser(ctx context.Context, _ string) (platform.User, error) {
	<-ctx.Done()
	return platform.User{}, ctx.Err()
}

func TestHungLookupFailsTheRequest(t *testing.T) {
	keys, key := registryWithAlice(t)
	synctest.Test(t, func(t *testing.T) { // the bubble's clock passes lookupTimeout at once
		if _, err := New(keys, hungPlatform{}, "").GetUserAccount(key.AccessKey); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want a deadline error, not a wait without end", err)
		}
	})
}
