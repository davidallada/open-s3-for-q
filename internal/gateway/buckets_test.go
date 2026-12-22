package gateway

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/versity/versitygw/auth"
	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/s3response"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

func TestApplyLinksTheRegisteredBuckets(t *testing.T) {
	stateDir, share := t.TempDir(), t.TempDir()
	linkDir := filepath.Join(stateDir, "buckets")
	for _, dir := range []string{"kept", "old/place", "new/place", "removed"} {
		if err := os.MkdirAll(filepath.Join(share, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// What an earlier run left: a link nobody repaired behind, and a backend directory.
	if err := os.MkdirAll(filepath.Join(linkDir, ".vgwlocks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(share, filepath.Join(linkDir, "stale")); err != nil {
		t.Fatal(err)
	}
	state := registry.State{
		Spaces: []registry.Space{{Name: "ssd", Path: share}},
		Buckets: []registry.Bucket{
			{Name: "kept", Space: "ssd", Dir: "kept"}, {Name: "moved", Space: "ssd", Dir: "old/place"},
			{Name: "removed", Space: "ssd", Dir: "removed"},
		},
	}
	links := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		entries, err := os.ReadDir(linkDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if target, err := os.Readlink(filepath.Join(linkDir, e.Name())); err == nil {
				got[e.Name()] = target
			}
		}
		return got
	}

	g, err := Open(stateDir, "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := links(); len(got) != 0 {
		t.Fatalf("links before the first Apply: %v, want none", got)
	}
	if err := g.Apply(t.Context(), func() registry.State { return state }); err != nil {
		t.Fatal(err)
	}

	state.Buckets = []registry.Bucket{
		{Name: "kept", Space: "ssd", Dir: "kept"}, {Name: "moved", Space: "ssd", Dir: "new/place"},
		{Name: "orphan", Space: "no-such-space", Dir: "x"}, {Name: "away", Space: "ssd", Dir: "not-there"},
	}
	if err := g.Apply(t.Context(), func() registry.State { return state }); err == nil {
		t.Error("Apply returned nil, want an error naming the buckets it closed")
	}
	if err := g.Apply(t.Context(), func() registry.State { return state }); err != nil {
		t.Errorf("second Apply = %v, want nil: it closed no bucket", err)
	}
	got := links()
	want := map[string]string{"kept": filepath.Join(share, "kept"), "moved": filepath.Join(share, "new/place")}
	if len(got) != len(want) || got["kept"] != want["kept"] || got["moved"] != want["moved"] {
		t.Errorf("links = %v, want %v", got, want)
	}
	if err := g.Closed(); err == nil || !strings.Contains(err.Error(), "bucket orphan is not served") || !strings.Contains(err.Error(), "bucket away is not served") {
		t.Errorf("Closed() = %v, want orphan and away", err)
	}
	closed := g.ClosedBuckets()
	if len(closed) != 2 || !strings.Contains(closed["away"], filepath.Join(share, "not-there")+" is missing") {
		t.Errorf("ClosedBuckets() = %v, want orphan and away, each with its reason", closed)
	}
	for name, reason := range closed {
		if strings.Contains(reason, "<?xml") {
			t.Errorf("the reason for %s is XML: %s", name, reason)
		}
	}
	if _, err := os.Stat(filepath.Join(linkDir, ".vgwlocks")); err != nil {
		t.Error("a directory that is not a bucket link was removed")
	}
}

// The owner reads why a bucket is not served. When the folder of a served
// bucket goes away, that is its path and that it is missing, never the
// gateway's XML.
func TestApplySaysTheFolderOfAServedBucketIsMissing(t *testing.T) {
	share := t.TempDir()
	folder := filepath.Join(share, "b")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	state := func() registry.State {
		return registry.State{
			Spaces:  []registry.Space{{Name: "ssd", Path: share}},
			Buckets: []registry.Bucket{{Name: "b", Space: "ssd", Dir: "b"}},
		}
	}
	g, err := Open(t.TempDir(), "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Apply(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}

	err = g.Apply(t.Context(), state)
	reason := g.ClosedBuckets()["b"]
	if !strings.Contains(reason, folder+" is missing") || strings.Contains(reason, "<") || strings.Contains(reason, "APIError") {
		t.Errorf("reason = %q, want the folder %s and that it is missing, in plain words", reason, folder)
	}
	if want := "bucket b is not served: " + reason; err == nil || err.Error() != want {
		t.Errorf("Apply = %v, want %q", err, want)
	}
}

// A bucket that cannot be stopped is reported, and every other bucket still
// gets its access from the registry.
func TestApplyUpdatesTheOtherBucketsWhenOneCannotBeStopped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes links from a read-only directory")
	}
	stateDir, share := t.TempDir(), t.TempDir()
	for _, dir := range []string{"gone", "kept"} {
		if err := os.Mkdir(filepath.Join(share, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	state := registry.State{
		Spaces:  []registry.Space{{Name: "ssd", Path: share, Users: []string{"alice"}}},
		Buckets: []registry.Bucket{{Name: "gone", Space: "ssd", Dir: "gone"}, {Name: "kept", Space: "ssd", Dir: "kept"}},
	}
	current := func() registry.State { return state }
	g, err := Open(stateDir, "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Apply(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	// A link that cannot be removed: its directory is read-only.
	linkDir := filepath.Join(stateDir, "buckets")
	if err := os.Chmod(linkDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(linkDir, 0o700) })

	state.Buckets = state.Buckets[1:]
	state.Keys = []registry.Key{{AccessKey: "alice-key", User: "alice", Access: registry.FullAccess}}
	if err := g.Apply(t.Context(), current); err == nil || !strings.Contains(err.Error(), "bucket gone could not be stopped") {
		t.Errorf("Apply = %v, want an error naming the bucket that could not be stopped", err)
	}
	if err := g.Closed(); err == nil || !strings.Contains(err.Error(), "bucket gone could not be stopped") {
		t.Errorf("Closed() = %v, want it to name the bucket that could not be stopped, so it is tried again", err)
	}
	policy, err := g.be.GetBucketPolicy(t.Context(), "kept")
	if err != nil || !strings.Contains(string(policy), "alice-key") {
		t.Errorf("policy of kept = %s, %v; want it to name alice-key", policy, err)
	}
}

// A bucket whose link something other than the server removed is closed by one Apply and served again by the next.
func TestApplyMakesALostLinkAgain(t *testing.T) {
	stateDir, share := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := func() registry.State {
		return registry.State{
			Spaces:  []registry.Space{{Name: "ssd", Path: share}},
			Buckets: []registry.Bucket{{Name: "b", Space: "ssd", Dir: "b"}},
		}
	}
	g, err := Open(stateDir, "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Apply(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(stateDir, "buckets", "b")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	if err := g.Apply(t.Context(), state); err == nil {
		t.Error("Apply without the link returned nil, want the bucket closed")
	}
	if err := g.Apply(t.Context(), state); err != nil {
		t.Errorf("the next Apply = %v, want nil", err)
	}
	if err := g.Closed(); err != nil {
		t.Errorf("Closed() = %v, want nil: the bucket is served again", err)
	}
	if _, err := os.Readlink(link); err != nil {
		t.Errorf("the link was not made again: %v", err)
	}
}

// Any other error of the gateway reaches the owner as its description, not XML.
func TestApplySaysWhyTheOwnerCannotBeSetInPlainWords(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes xattrs on a read-only folder")
	}
	share := t.TempDir()
	// A folder the process cannot write: versitygw answers AccessDenied to the owner's xattr.
	if err := os.Mkdir(filepath.Join(share, "b"), 0o555); err != nil {
		t.Fatal(err)
	}
	g, err := Open(t.TempDir(), "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	_ = g.Apply(t.Context(), func() registry.State {
		return registry.State{
			Spaces:  []registry.Space{{Name: "ssd", Path: share}},
			Buckets: []registry.Bucket{{Name: "b", Space: "ssd", Dir: "b"}},
		}
	})
	if reason, want := g.ClosedBuckets()["b"], "cannot set its owner: Access Denied"; reason != want {
		t.Errorf("reason = %q, want %q", reason, want)
	}
}

// allKnown resolves every access key, as our IAM service does for keys it has.
type allKnown struct{ auth.IAMService }

func (allKnown) ResolveAccounts([]string) ([]string, error) { return nil, nil }

// versitygw validates a policy only when a client sends one; ours are written directly, so a
// test holds them to the same rules.
func TestGeneratedPoliciesAreValid(t *testing.T) {
	for name, p := range map[string][]byte{
		"readers only":        policy("bucket-a", []string{"r"}, nil),
		"readers and writers": policy("bucket-a", []string{"r", "w"}, []string{"w"}),
	} {
		if err := auth.ValidatePolicyDocument(p, "bucket-a", allKnown{}); err != nil {
			t.Errorf("%s: %v\n%s", name, err, p)
		}
	}
}

func TestNoKeyRemovesThePolicy(t *testing.T) {
	if p := policy("bucket-a", nil, nil); p != nil {
		t.Errorf("policy with no keys = %s, want none", p)
	}
}

// refusingWrites is a gateway serving the bucket b to alice's key, or to no key, over a folder that
// from then on takes no write: its owner and policy can be read, and not changed.
func refusingWrites(t *testing.T, keys []registry.Key) (*Gateway, *registry.State, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes xattrs on a read-only folder")
	}
	share := t.TempDir()
	folder := filepath.Join(share, "b")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	state := &registry.State{
		Spaces:  []registry.Space{{Name: "ssd", Path: share, Users: []string{"alice"}}},
		Buckets: []registry.Bucket{{Name: "b", Space: "ssd", Dir: "b"}},
		Keys:    keys,
	}
	g, err := Open(t.TempDir(), "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Apply(t.Context(), func() registry.State { return *state }); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	return g, state, folder
}

var aliceKey = registry.Key{AccessKey: "alice-key", User: "alice", Access: registry.FullAccess}

// A bucket whose owner and policy are already the wanted ones needs no write, so a folder that
// refuses one keeps being served, also after a restart.
func TestApplyWritesNothingThatIsAlreadyStored(t *testing.T) {
	for name, keys := range map[string][]registry.Key{"with a policy": {aliceKey}, "with none": nil} {
		t.Run(name, func(t *testing.T) {
			g, state, _ := refusingWrites(t, keys)
			current := func() registry.State { return *state }
			if err := g.Apply(t.Context(), current); err != nil {
				t.Errorf("Apply of what is stored = %v, want nil", err)
			}
			// Opened after the last use of g: the backend works from its own directory, the process's.
			again, err := Open(t.TempDir(), "admin", nil, func(string) {})
			if err != nil {
				t.Fatal(err)
			}
			if err := again.Apply(t.Context(), current); err != nil {
				t.Errorf("Apply after a restart = %v, want nil", err)
			}
		})
	}
}

// A bucket whose owner or policy is not the wanted one, and cannot be written, is closed: its
// folder would otherwise keep the access of an earlier state.
func TestApplyClosesABucketItCannotChange(t *testing.T) {
	for name, tc := range map[string]struct {
		keys   []registry.Key
		change func(g *Gateway, state *registry.State)
		want   string
	}{
		"another owner":     {nil, func(g *Gateway, _ *registry.State) { g.adminKey = "other" }, "cannot set its owner"},
		"a key more":        {nil, func(_ *Gateway, s *registry.State) { s.Keys = []registry.Key{aliceKey} }, "cannot set its access policy"},
		"the last key gone": {[]registry.Key{aliceKey}, func(_ *Gateway, s *registry.State) { s.Keys = nil }, "cannot set its access policy"},
	} {
		t.Run(name, func(t *testing.T) {
			g, state, _ := refusingWrites(t, tc.keys)
			tc.change(g, state)
			_ = g.Apply(t.Context(), func() registry.State { return *state })
			if reason := g.ClosedBuckets()["b"]; !strings.Contains(reason, tc.want) {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}

// unreadable is a backend whose owner and policy cannot be read; it counts the writes.
type unreadable struct {
	backend.Backend
	owners, policies int
}

func (*unreadable) GetBucketAcl(context.Context, *s3.GetBucketAclInput) ([]byte, error) {
	return nil, errors.New("read-failed")
}

func (*unreadable) GetBucketPolicy(context.Context, string) ([]byte, error) {
	return nil, errors.New("read-failed")
}

func (u *unreadable) PutBucketAcl(context.Context, string, []byte) error {
	u.owners++
	return nil
}

func (u *unreadable) PutBucketPolicy(context.Context, string, []byte) error {
	u.policies++
	return nil
}

// A value that cannot be read may be anything, a policy where none is wanted too: it is written.
func TestAnOwnerOrPolicyThatCannotBeReadIsWritten(t *testing.T) {
	be := &unreadable{}
	if _, err := setAccess(t.Context(), be, registry.State{}, registry.Bucket{Name: "b"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if be.owners != 1 || be.policies != 1 {
		t.Errorf("wrote the owner %d times and the policy %d times, want once each", be.owners, be.policies)
	}
}

// noted remembers whether the context of its last write was cancelled, and what g then counted as under way.
type noted struct {
	backend.Backend
	g      *Gateway
	err    error
	writes map[write]int
}

func (n *noted) note(ctx context.Context) { n.err, n.writes = ctx.Err(), maps.Clone(n.g.writes) }

func (n *noted) PutObject(ctx context.Context, _ s3response.PutObjectInput) (s3response.PutObjectOutput, error) {
	n.note(ctx)
	return s3response.PutObjectOutput{}, nil
}

func (n *noted) CopyObject(ctx context.Context, _ s3response.CopyObjectInput) (s3response.CopyObjectOutput, error) {
	n.note(ctx)
	return s3response.CopyObjectOutput{}, nil
}

func (n *noted) CompleteMultipartUpload(ctx context.Context, _ *s3.CompleteMultipartUploadInput) (s3response.CompleteMultipartUploadResult, string, error) {
	n.note(ctx)
	return s3response.CompleteMultipartUploadResult{}, "", nil
}

func (n *noted) UploadPart(ctx context.Context, _ *s3.UploadPartInput) (*s3.UploadPartOutput, error) {
	n.note(ctx)
	return nil, nil
}

func (n *noted) UploadPartCopy(ctx context.Context, _ *s3.UploadPartCopyInput) (s3response.CopyPartResult, error) {
	n.note(ctx)
	return s3response.CopyPartResult{}, nil
}

// A stop cancels the requests under way and waits for them: the ones that store an object do so.
func TestAStopDoesNotCancelAWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	be := &noted{g: &Gateway{writes: map[write]int{}}}
	r := registeredBucketsOnly{be, be.g}
	for name, write := range map[string]func(){
		"PutObject":               func() { r.PutObject(ctx, s3response.PutObjectInput{}) },
		"CopyObject":              func() { r.CopyObject(ctx, s3response.CopyObjectInput{}) },
		"CompleteMultipartUpload": func() { r.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{}) },
	} {
		if write(); be.err != nil {
			t.Errorf("%s was given a context with %v", name, be.err)
		}
	}
}

// Every request that keeps files in the staging directory counts as under way, for as long as it runs.
func TestWritesAreCountedWhileTheyRun(t *testing.T) {
	be := &noted{g: &Gateway{writes: map[write]int{}}}
	r := registeredBucketsOnly{be, be.g}
	ctx, b := t.Context(), aws.String("b")
	one := map[write]int{{bucket: "b"}: 1}
	for name, tc := range map[string]struct {
		request func()
		want    map[write]int
	}{
		"PutObject":      {func() { r.PutObject(ctx, s3response.PutObjectInput{Bucket: b}) }, one},
		"CopyObject":     {func() { r.CopyObject(ctx, s3response.CopyObjectInput{Bucket: b}) }, one},
		"UploadPart":     {func() { r.UploadPart(ctx, &s3.UploadPartInput{Bucket: b}) }, one},
		"UploadPartCopy": {func() { r.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: b}) }, one},
		"CompleteMultipartUpload": {
			func() {
				r.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: b, UploadId: aws.String("up")})
			},
			map[write]int{{bucket: "b"}: 1, {"b", "up"}: 1},
		},
	} {
		if tc.request(); !maps.Equal(be.writes, tc.want) {
			t.Errorf("during %s the writes under way are %v; want %v", name, be.writes, tc.want)
		}
		if len(be.g.writes) != 0 {
			t.Errorf("after %s the writes under way are %v; want none", name, be.g.writes)
		}
	}
}
