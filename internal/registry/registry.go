// Package registry is the app's own state: the spaces and buckets it serves,
// and which access keys exist for which NAS user. It is one JSON file,
// readable by its owner only.
package registry

import (
	"cmp"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Key is one S3 access key. The secret is stored as is, because SigV4 needs
// the raw secret to check a signature; the file mode is the protection.
type Key struct {
	AccessKey string    `json:"access_key"`
	SecretKey string    `json:"secret_key"`
	User      string    `json:"user"` // NAS user name
	Created   time.Time `json:"created"`
	Label     string    `json:"label,omitempty"` // free text: what the key is for
	Access    Access    `json:"access"`
	Off       bool      `json:"off,omitempty"` // refused until turned on again; kept with its secret
}

// Level is what a key may do in a bucket.
type Level string

const (
	ReadOnly  Level = "read"      // list and read objects
	ReadWrite Level = "readwrite" // also write, overwrite and delete them
)

// Access is what a key may do where, always within its user's spaces. Every, when set, is its
// level in every bucket of those spaces, now and later; otherwise Buckets gives its level in
// each bucket it names, and it reaches no other. The zero Access reaches no bucket.
type Access struct {
	Every   Level            `json:"every,omitempty"`
	Buckets map[string]Level `json:"buckets,omitempty"`
}

// FullAccess is a key's access unless it is limited: read and write in every bucket of its
// user's spaces.
var FullAccess = Access{Every: ReadWrite}

// String says what a key with this access may do where, for the activity log and the console.
func (a Access) String() string {
	names := map[Level]string{ReadWrite: "read and write", ReadOnly: "read only"}
	if a.Every != "" {
		return names[a.Every] + " in every bucket of its spaces"
	}
	byLevel := map[Level][]string{}
	for _, b := range slices.Sorted(maps.Keys(a.Buckets)) {
		byLevel[a.Buckets[b]] = append(byLevel[a.Buckets[b]], b)
	}
	var parts []string
	for _, l := range []Level{ReadWrite, ReadOnly} {
		if byLevel[l] != nil {
			parts = append(parts, names[l]+" in "+strings.Join(byLevel[l], ", "))
		}
	}
	if parts == nil {
		return "no bucket"
	}
	return strings.Join(parts, "; ")
}

// Space is a NAS share registered for S3, with the users who may use it.
type Space struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`  // absolute path of the share
	Users []string `json:"users"` // NAS user names with full access to its buckets
}

// Bucket is a folder in a space. Bucket names are unique across all spaces,
// because S3 clients address a bucket by name only.
type Bucket struct {
	Name  string `json:"name"`
	Space string `json:"space"`
	Dir   string `json:"dir"` // folder, relative to the space's path
}

// Backup is where the state directory is backed up, the password it is encrypted with, and how
// many backups are kept. The password is a secret like the keys': nothing shows it.
type Backup struct {
	Folder   string `json:"folder"` // absolute path of a folder in a share
	Password string `json:"password"`
	Keep     int    `json:"keep"`
}

// State is everything in the registry.
type State struct {
	Keys    []Key    `json:"keys"`
	Spaces  []Space  `json:"spaces"`
	Buckets []Bucket `json:"buckets"`
	Backup  *Backup  `json:"backup,omitempty"` // nil: no backup
}

// Registry holds the state in memory and writes every change to disk before
// it returns. It holds a few dozen records, so lookups are plain scans.
type Registry struct {
	path     string
	changing sync.Mutex   // held for a whole change, the save included, so changes go one at a time
	mu       sync.RWMutex // guards state; never held while the file is written, or requests would wait for the disk
	state    State
}

// Open loads the registry at path. A missing file is an empty registry; a
// file that cannot be read or parsed is an error, never an empty registry.
func Open(path string) (*Registry, error) {
	r := &Registry{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if r.state, err = parse(data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, nil
}

// onDisk is the registry file. It keeps its keys in an object by access key. Up to 0.4.0 they
// were a list, of keys with full access; a server of that age cannot read an object, so after a
// downgrade it stops at start, instead of giving every limited key full access.
type onDisk[K any] struct {
	Keys    K        `json:"keys"`
	Spaces  []Space  `json:"spaces"`
	Buckets []Bucket `json:"buckets"`
	Backup  *Backup  `json:"backup,omitempty"`
}

// parse reads a registry file, of either age.
func parse(data []byte) (State, error) {
	var f onDisk[json.RawMessage]
	if err := json.Unmarshal(data, &f); err != nil {
		return State{}, err
	}
	s := State{Spaces: f.Spaces, Buckets: f.Buckets, Backup: f.Backup}
	var byID map[string]Key
	switch err := json.Unmarshal(f.Keys, &byID); {
	case len(f.Keys) == 0:
	case err == nil:
		for id, k := range byID {
			// The file is written by access_key: keys without one would become a single entry.
			if k.AccessKey != id {
				return State{}, fmt.Errorf("the key %q has the access_key %q: both must be the same", id, k.AccessKey)
			}
		}
		s.Keys = slices.SortedFunc(maps.Values(byID), compareKeys)
	case json.Unmarshal(f.Keys, &s.Keys) == nil:
		for i := range s.Keys {
			if s.Keys[i].AccessKey == "" {
				return State{}, fmt.Errorf("a key of the user %q has no access_key", s.Keys[i].User)
			}
			s.Keys[i].Access = FullAccess
		}
	default:
		return State{}, err
	}
	return s, nil
}

// compareKeys orders keys by when they were made. The bucket policies list them in this order and
// are compared byte for byte, so it must be the same before and after a restart.
func compareKeys(a, b Key) int {
	return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.AccessKey, b.AccessKey))
}

// marshal is the file of a state.
func (s State) marshal() ([]byte, error) {
	f := onDisk[map[string]Key]{Keys: make(map[string]Key, len(s.Keys)), Spaces: s.Spaces, Buckets: s.Buckets, Backup: s.Backup}
	for _, k := range s.Keys {
		f.Keys[k.AccessKey] = k
	}
	return json.MarshalIndent(f, "", "  ")
}

// Key returns the key with this access key ID.
func (r *Registry) Key(accessKey string) (Key, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	i := slices.IndexFunc(r.state.Keys, func(k Key) bool { return k.AccessKey == accessKey })
	if i < 0 {
		return Key{}, false
	}
	return r.state.Keys[i], true
}

// State returns a copy of everything in the registry.
func (r *Registry) State() State {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state.clone()
}

// clone copies the state deeply enough that no slice is shared with s.
func (s State) clone() State {
	c := State{Keys: slices.Clone(s.Keys), Spaces: slices.Clone(s.Spaces), Buckets: slices.Clone(s.Buckets)}
	for i := range c.Keys {
		c.Keys[i].Access.Buckets = maps.Clone(c.Keys[i].Access.Buckets)
	}
	for i := range c.Spaces {
		c.Spaces[i].Users = slices.Clone(c.Spaces[i].Users)
	}
	if s.Backup != nil {
		b := *s.Backup
		c.Backup = &b
	}
	return c
}

// Space returns the space with this name.
func (s State) Space(name string) (Space, bool) {
	i := slices.IndexFunc(s.Spaces, func(sp Space) bool { return sp.Name == name })
	if i < 0 {
		return Space{}, false
	}
	return s.Spaces[i], true
}

// Bucket returns the bucket with this name.
func (s State) Bucket(name string) (Bucket, bool) {
	i := slices.IndexFunc(s.Buckets, func(b Bucket) bool { return b.Name == name })
	if i < 0 {
		return Bucket{}, false
	}
	return s.Buckets[i], true
}

// OnSpace reports whether user is on the list of the bucket's space: a key of the user can be
// given access to the bucket.
func (s State) OnSpace(user string, b Bucket) bool {
	space, ok := s.Space(b.Space)
	return ok && slices.Contains(space.Users, user)
}

// Level is what a key may do in a bucket; empty when it reaches it not at all.
func (s State) Level(k Key, b Bucket) Level {
	switch {
	case !s.OnSpace(k.User, b):
		return ""
	case k.Access.Every != "":
		return k.Access.Every
	}
	return k.Access.Buckets[b.Name]
}

// checkAccess refuses access a key of user cannot have: an unknown level, or a bucket that is
// not there or that the user is not on the space of.
func (s State) checkAccess(user string, a Access) (Access, error) {
	known := func(l Level) bool { return l == ReadOnly || l == ReadWrite }
	if a.Every != "" {
		if !known(a.Every) || len(a.Buckets) > 0 {
			return Access{}, invalid("A key either has read or readwrite in every bucket, or names its buckets with a level each, not both.")
		}
		return Access{Every: a.Every}, nil
	}
	for name, l := range a.Buckets {
		if !known(l) {
			return Access{}, invalid("%q is not a level for the bucket %s: use read or readwrite.", l, name)
		}
		b, ok := s.Bucket(name)
		if !ok {
			return Access{}, invalid("There is no bucket named %s. It may have been removed.", name)
		}
		if !s.OnSpace(user, b) {
			return Access{}, invalid("%s is not a user of the space %s, so a key of it cannot reach the bucket %s. Put %s on the space first.", user, b.Space, name, user)
		}
	}
	if len(a.Buckets) == 0 {
		a.Buckets = nil
	}
	return a, nil
}

// CheckLabel refuses a label CreateKey would refuse, for its form.
func CheckLabel(label string) error {
	if utf8.RuneCountInString(label) > 64 || strings.ContainsFunc(label, unicode.IsControl) {
		return invalid("A label is at most 64 characters, without tabs or line breaks. Shorten it.")
	}
	return nil
}

// CreateKey makes a new access key for a NAS user, with this access, and saves
// it. It returns the key with its secret.
func (r *Registry) CreateKey(user, label string, access Access) (Key, error) {
	if user == "" {
		return Key{}, invalid("A key needs the name of its NAS user.")
	}
	label = strings.TrimSpace(label)
	if err := CheckLabel(label); err != nil {
		return Key{}, err
	}
	var raw [15 + 30]byte
	rand.Read(raw[:])
	k := Key{
		// 20 characters of A-Z2-7 and 40 of URL-safe base64, the lengths AWS uses.
		AccessKey: base32.StdEncoding.EncodeToString(raw[:15])[:20],
		SecretKey: base64.RawURLEncoding.EncodeToString(raw[15:]),
		User:      user,
		Created:   time.Now().UTC().Truncate(time.Second),
		Label:     label,
	}
	// The console's commands for aws and mc carry the secret as a word of its own, and both read
	// one that starts with "-" as an option.
	if strings.HasPrefix(k.SecretKey, "-") {
		return r.CreateKey(user, label, access)
	}
	if err := r.change(func(s *State) error {
		var err error
		if k.Access, err = s.checkAccess(user, access); err != nil {
			return err
		}
		s.Keys = append(s.Keys, k)
		slices.SortFunc(s.Keys, compareKeys)
		return nil
	}); err != nil {
		return Key{}, err
	}
	return k, nil
}

// spaceName keeps a space's name usable as one segment of a URL path.
var spaceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// AddSpace registers a share.
func (r *Registry) AddSpace(sp Space) error {
	if !spaceName.MatchString(sp.Name) {
		return invalid("The name %q cannot be used for a space: a name is letters, digits, '.', '_' and '-', and starts with a letter or digit. Change it.", sp.Name)
	}
	if !filepath.IsAbs(sp.Path) {
		return invalid("The space %s needs a full path, starting with /, not %s.", sp.Name, sp.Path)
	}
	return r.change(func(s *State) error {
		if _, taken := s.Space(sp.Name); taken {
			return invalid("A space named %s is already registered. Pick another name.", sp.Name)
		}
		s.Spaces = append(s.Spaces, sp)
		return nil
	})
}

// ErrNotFound means the named space, bucket or key is not in the registry.
// ErrInvalid means the registry refused the change as asked. Any other error
// from a change is a failure to save it.
var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid")
)

// refusal is a change refused: errors.Is(err, kind) holds, and the text is the reason alone,
// a sentence the console shows the owner as it is.
type refusal struct {
	kind error
	text string
}

func (e refusal) Error() string     { return e.text }
func (e refusal) Is(err error) bool { return err == e.kind }

func invalid(format string, args ...any) error {
	return refusal{ErrInvalid, fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return refusal{ErrNotFound, fmt.Sprintf(format, args...)}
}

const noSpace = "There is no space named %s. It may have been removed already."

// NoSpace is the refusal of a change to a space that is not in the registry.
func NoSpace(name string) error { return notFound(noSpace, name) }

// NoKey is the refusal of a key that is not in the registry.
func NoKey(accessKey string) error {
	return notFound("There is no key %s. It may have been revoked already.", accessKey)
}

// remove deletes the one record that matches, or returns gone.
func remove[T any](list *[]T, match func(T) bool, gone error) error {
	n := len(*list)
	*list = slices.DeleteFunc(*list, match)
	if len(*list) == n {
		return gone
	}
	return nil
}

// DeleteKey revokes an access key.
func (r *Registry) DeleteKey(accessKey string) error {
	return r.change(func(s *State) error {
		return remove(&s.Keys, func(k Key) bool { return k.AccessKey == accessKey }, NoKey(accessKey))
	})
}

// SetKeyAccess replaces what a key may do where.
func (r *Registry) SetKeyAccess(accessKey string, access Access) error {
	return r.change(func(s *State) error {
		i := slices.IndexFunc(s.Keys, func(k Key) bool { return k.AccessKey == accessKey })
		if i < 0 {
			return NoKey(accessKey)
		}
		var err error
		s.Keys[i].Access, err = s.checkAccess(s.Keys[i].User, access)
		return err
	})
}

// SetKeyOff turns a key off, or on again.
func (r *Registry) SetKeyOff(accessKey string, off bool) error {
	return r.change(func(s *State) error {
		i := slices.IndexFunc(s.Keys, func(k Key) bool { return k.AccessKey == accessKey })
		if i < 0 {
			return NoKey(accessKey)
		}
		s.Keys[i].Off = off
		return nil
	})
}

// pruneAccess takes off every key the buckets its user can no longer be given: a bucket removed,
// or one on a space the user was taken off. So access does not come back with a reused name or a
// user put back, and a key left with none reaches none: access never widens by itself.
func (s *State) pruneAccess() {
	for _, k := range s.Keys {
		maps.DeleteFunc(k.Access.Buckets, func(name string, _ Level) bool {
			b, ok := s.Bucket(name)
			return !ok || !s.OnSpace(k.User, b)
		})
	}
}

// SetSpaceUsers replaces a space's access list.
func (r *Registry) SetSpaceUsers(space string, users []string) error {
	return r.change(func(s *State) error {
		i := slices.IndexFunc(s.Spaces, func(o Space) bool { return o.Name == space })
		if i < 0 {
			return NoSpace(space)
		}
		s.Spaces[i].Users = slices.Clone(users)
		return nil
	})
}

// AddUser puts a NAS user on the lists of these spaces, in one saved change. It returns the
// spaces the user was not on before.
func (r *Registry) AddUser(user string, spaces []string) (added []string, err error) {
	err = r.change(func(s *State) error {
		for _, space := range spaces {
			i := slices.IndexFunc(s.Spaces, func(o Space) bool { return o.Name == space })
			if i < 0 {
				return NoSpace(space)
			}
			if !slices.Contains(s.Spaces[i].Users, user) {
				s.Spaces[i].Users = append(s.Spaces[i].Users, user)
				added = append(added, space)
			}
		}
		return nil
	})
	return added, err
}

// RemoveUser takes a NAS user off every space's list and deletes its keys, in
// one saved change. The NAS account is not touched.
func (r *Registry) RemoveUser(user string) error {
	return r.change(func(s *State) error {
		n := len(s.Keys)
		s.Keys = slices.DeleteFunc(s.Keys, func(k Key) bool { return k.User == user })
		found := len(s.Keys) != n
		for i := range s.Spaces {
			n := len(s.Spaces[i].Users)
			s.Spaces[i].Users = slices.DeleteFunc(s.Spaces[i].Users, func(u string) bool { return u == user })
			found = found || len(s.Spaces[i].Users) != n
		}
		if !found {
			return notFound("The user %s is on no space and has no keys. It may have been removed already.", user)
		}
		return nil
	})
}

// RemoveSpace unregisters a space that has no buckets. The share is not touched.
func (r *Registry) RemoveSpace(space string) error {
	return r.change(func(s *State) error {
		if slices.ContainsFunc(s.Buckets, func(b Bucket) bool { return b.Space == space }) {
			return invalid("The space %s still has buckets.", space)
		}
		return remove(&s.Spaces, func(o Space) bool { return o.Name == space }, NoSpace(space))
	})
}

// RemoveBucket unregisters a bucket. Its folder and files are not touched.
func (r *Registry) RemoveBucket(bucket string) error {
	return r.change(func(s *State) error {
		return remove(&s.Buckets, func(b Bucket) bool { return b.Name == bucket }, notFound("There is no bucket named %s. It may have been removed already.", bucket))
	})
}

// bucketName is the S3 rule for names that work in path-style addressing; S3 also refuses "..",
// which RE2 cannot say here.
var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// addressName is a name in the form of an IPv4 address, as versitygw matches it
// (s3api/utils/utils.go): it refuses every request to such a bucket.
var addressName = regexp.MustCompile(`^([0-9]{1,3}\.){3}[0-9]{1,3}$`)

// CheckBucketName refuses a name AddBucket would refuse for its form.
func CheckBucketName(name string) error {
	if !bucketName.MatchString(name) || strings.Contains(name, "..") {
		return invalid("The name %q is not a valid S3 bucket name. Use 3 to 63 lower-case letters, digits, hyphens and single dots, starting and ending with a letter or digit.", name)
	}
	if addressName.MatchString(name) {
		return invalid("The name %q is not a valid S3 bucket name: it has the form of an IP address. Pick another name.", name)
	}
	return nil
}

// AddBucket registers a folder of a space as a bucket.
func (r *Registry) AddBucket(b Bucket) error {
	if err := CheckBucketName(b.Name); err != nil {
		return err
	}
	// IsLocal refuses absolute paths and ones that climb out with "..";
	// Clean catches ".", "./" and "a/..", which IsLocal allows but name the space itself.
	if !filepath.IsLocal(b.Dir) || filepath.Clean(b.Dir) == "." {
		return invalid("The folder %s is not inside the space. Pick a folder in it.", b.Dir)
	}
	return r.change(func(s *State) error {
		if slices.ContainsFunc(s.Buckets, func(o Bucket) bool { return o.Name == b.Name }) {
			return invalid("Another bucket has the name %s. Pick another name.", b.Name)
		}
		if _, ok := s.Space(b.Space); !ok {
			return invalid(noSpace, b.Space)
		}
		s.Buckets = append(s.Buckets, b)
		return nil
	})
}

// CheckBackupPassword refuses a password SetBackup would refuse, for its form.
func CheckBackupPassword(password string) error {
	if utf8.RuneCountInString(password) < 12 {
		return invalid("A backup password is at least 12 characters. Make it longer.")
	}
	return nil
}

// CheckBackupKeep refuses a number of backups to keep that SetBackup would refuse, for its form.
func CheckBackupKeep(keep int) error {
	if keep < 1 || keep > 365 {
		return invalid("Keep 1 to 365 backups.")
	}
	return nil
}

// SetBackup turns the backup of the state directory on, or changes it.
func (r *Registry) SetBackup(b Backup) error {
	if !filepath.IsAbs(b.Folder) {
		return invalid("The backup folder needs a full path, starting with /, not %s.", b.Folder)
	}
	if err := CheckBackupPassword(b.Password); err != nil {
		return err
	}
	if err := CheckBackupKeep(b.Keep); err != nil {
		return err
	}
	return r.change(func(s *State) error {
		s.Backup = &b
		return nil
	})
}

// ClearBackup turns the backup off. Backups already written are not touched.
func (r *Registry) ClearBackup() error {
	return r.change(func(s *State) error {
		if s.Backup == nil {
			return notFound("The backup is off already.")
		}
		s.Backup = nil
		return nil
	})
}

// saveFile is WriteFile. A variable so a test can hold a save.
var saveFile = WriteFile

// change applies edit to a copy of the state and keeps it only if it was
// saved, so memory never runs ahead of the file. Until then readers get the
// state before the change.
func (r *Registry) change(edit func(*State) error) error {
	r.changing.Lock()
	defer r.changing.Unlock()
	next := r.State()
	if err := edit(&next); err != nil {
		return err
	}
	next.pruneAccess()
	data, err := next.marshal()
	if err != nil {
		return err
	}
	if err := saveFile(r.path, data); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = next
	return nil
}

// WriteFile writes data to a temp file, readable by its owner only, and
// renames it over path, so a crash leaves either the old file or the new one.
func WriteFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// Without this a power cut can bring the old file back, and with it a revoked key.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
