package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

//go:embed static templates
var files embed.FS

// contentHash is the hash of an embedded file: its ETag, and a part of its address in the pages, so that
// a page never gets the file of another version, not even one the browser takes from its cache unasked.
func contentHash(name string) (string, error) {
	data, err := files.ReadFile(name)
	return fmt.Sprintf("%x", sha256.Sum256(data)), err
}

// pages are the console's pages, in the order the navigation lists them.
var pages = []struct{ Name, Path, Title string }{
	{"overview", "/", "Overview"},
	{"users", "/users", "Users and keys"},
	{"spaces", "/spaces", "Spaces"},
	{"buckets", "/buckets", "Buckets"},
	{"activity", "/activity", "Activity"},
	{"backup", "/backup", "Backup"},
	{"about", "/about", "About"},
}

var consoleTemplate = template.Must(template.New("").Funcs(template.FuncMap{
	"pages": func() any { return pages },
	"hash":  contentHash,
	"join":  strings.Join,
	"lower": strings.ToLower,
	"has":   slices.Contains[[]string],
	// few lists up to three names, or the first three and a count of the rest.
	"few": func(list []string) string {
		if len(list) <= 3 {
			return strings.Join(list, ", ")
		}
		return fmt.Sprintf("%s +%d more", strings.Join(list[:3], ", "), len(list)-3)
	},
	"count": count,
	"kept":  kept,
	"dict":  dict,
}).ParseFS(files, "templates/*.html"))

// count is a number with its noun, one or many.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// kept is what the backup keeps when it is set to n, by the rule in internal/backup.
func kept(n int) string {
	s := "newest " + count(n, "backup", "backups")
	if n > 1 {
		s += fmt.Sprintf(", and the last one of each of the newest %d days with a backup", n)
	}
	return s
}

// dict makes the arguments of a partial from pairs of a name and a value.
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("dict: %d arguments, want pairs of a name and a value", len(pairs))
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: argument %d is %T, want a string name", i+1, pairs[i])
		}
		m[name] = pairs[i+1]
	}
	return m, nil
}

// results are the messages a page shows after a change, by the code in its
// URL. {name} is the name of what was changed.
var results = map[string]string{
	"space-registered": "Space {name} registered. Next: create a bucket in it.",
	"space-saved":      "Users of {name} saved.",
	"space-removed":    "Space {name} removed.",
	"bucket-created":   "Bucket {name} created.",
	"bucket-removed":   "Bucket {name} removed.",
	"user-added":       "{name} added. Create a key for it from its row.",
	"user-removed":     "User {name} removed, and its keys revoked.",
	"key-created":      "Key for {name} created.",
	"key-revoked":      "Key {name} revoked.",
	"key-access-saved": "Access of the key {name} saved.",
	"key-off":          "Key {name} turned off.",
	"key-on":           "Key {name} turned on.",
	"retried":          "Retried: every bucket is served.",
	"still-closed":     "Retried: some buckets are still not served.",
	"backup-set":       "Backup set up. The first backup is being written now.",
	"backup-saved":     "Backup saved. A backup is being written now.",
	"backup-off":       "Backup turned off. The backups already written stay in their folder.",
}

// view is what one page shows.
type view struct {
	Path, Page, Title, Here string
	Admin                   bool
	Error                   string     // a failure that belongs to no form
	Result                  string     // the message after a change
	Q                       url.Values // the page's query, or the form that was refused
	Posted                  bool       // Q is a refused form
	Err                     string     // why it was refused
	ErrField                string     // the form's field Err is about, shown under it; empty: at the top
	errShown                bool       // an open panel or dialog showed Err
	Body                    template.HTML

	Endpoint, Region, StateDir, Version, S3Version string
	HTTPEndpoint                                   string // plain HTTP beside an https Endpoint; empty when off
	CertURL                                        string // where the console gives the HTTPS certificate; empty without TLS
	Metrics                                        string // the address Prometheus scrapes; empty when off

	State              registry.State // without secrets
	Spaces             []spaceView
	Map                []mapSegment // Overview's storage card
	Buckets            []bucketView
	Users              []userView // each user on a list or with a key
	NotServed, Missing int        // buckets not served; users not found on the NAS

	Shares    []shareView     // to register a space on, available ones first
	Accounts  []string        // the NAS's accounts, to pick users from
	Folders   []string        // in the share or space the open form names
	Away      map[string]bool // of the backup form's Folders, those that cannot be offered now
	FolderErr string          // why they could not be listed
	NewKey    *registry.Key
	Shown     bool // NewKey was made before: Show secret, not Create key

	LastBackup *BackupResult // nil before the first since the start

	LastUsed map[string]time.Time // access key -> when it was last used
	Activity []activity.Entry     // newest first
}

type spaceView struct {
	registry.Space
	NFS        bool   // its share can be written over NFS
	Used, Free string // of its filesystem; empty while the share is away
	Buckets    []string
	NotServed  int // of its buckets
	used, free uint64
	fs         syscall.Fsid
}

// mapSegment is one filesystem on the storage card: two spaces in one share
// share it, so their data is not counted twice.
type mapSegment struct {
	Names      []string // its spaces; the first is the one it links to
	Used, Free string   // empty while the share is away
	Fill, Size uint64   // bytes used, and used plus free: the meter
	NotServed  int
	fs         syscall.Fsid
}

type bucketView struct {
	registry.Bucket
	Path, URL string
	Closed    string   // why it is not served; empty while it is
	Users     []string // of its space
}

type userView struct {
	Name    string
	Missing bool // not found on the NAS
	Spaces  []string
	Keys    []registry.Key
}

type shareView struct {
	platform.Share
	Note, Free string
	Taken, NFS bool
}

// ShowErr is Err, for the open panel or dialog that shows it.
func (v *view) ShowErr() string {
	v.errShown = true
	return v.Err
}

// Still reports whether the open panel was open before this page load (a
// refused form, a link back to it, or the new key that replaces the Create key
// panel it was made in), so it does not animate in again.
func (v *view) Still() bool { return v.Posted || v.NewKey != nil || v.Q.Has("still") }

// Link is this page with a query, given as pairs of a name and a value; with none, no panel is open.
// Buckets keeps its space filter.
func (v *view) Link(pairs ...string) string {
	if in := v.Q.Get("in"); in != "" {
		pairs = append(pairs, "in", in)
	}
	link, sep := v.Here, "?"
	for i := 0; i < len(pairs); i += 2 {
		link, sep = link+sep+pairs[i]+"="+url.QueryEscape(pairs[i+1]), "&"
	}
	return link
}

// Dismiss is this page without the message after a change: an open panel stays open.
func (v *view) Dismiss() string {
	q := maps.Clone(v.Q)
	q.Del("done")
	q.Del("name")
	if len(q) == 0 {
		return v.Here
	}
	return v.Here + "?" + q.Encode()
}

func (v *view) Served() int { return len(v.Buckets) - v.NotServed }

func (v *view) AnyNFS() bool {
	return slices.ContainsFunc(v.Spaces, func(sp spaceView) bool { return sp.NFS })
}

// AllGood reports whether nothing on Overview needs a look: what its other cards and lines report too.
func (v *view) AllGood() bool {
	away := slices.ContainsFunc(v.Spaces, func(sp spaceView) bool { return sp.Used == "" })
	backupErr := v.State.Backup != nil && v.LastBackup != nil && v.LastBackup.Err != nil
	return v.NotServed == 0 && v.Missing == 0 && !v.AnyNFS() && !away && !backupErr
}

func (v *view) AvailableShares() int {
	n := 0
	for _, sh := range v.Shares {
		if !sh.Taken {
			n++
		}
	}
	return n
}

// find returns the first item that is the one asked for, or nil.
func find[T any](list []T, is func(*T) bool) *T {
	for i := range list {
		if is(&list[i]) {
			return &list[i]
		}
	}
	return nil
}

func (v *view) Space(name string) *spaceView {
	return find(v.Spaces, func(sp *spaceView) bool { return sp.Name == name })
}

func (v *view) Bucket(name string) *bucketView {
	return find(v.Buckets, func(b *bucketView) bool { return b.Name == name })
}

func (v *view) User(name string) *userView {
	return find(v.Users, func(u *userView) bool { return u.Name == name })
}

func (v *view) Share(name string) *shareView {
	return find(v.Shares, func(sh *shareView) bool { return sh.Name == name })
}

func (v *view) Key(accessKey string) *registry.Key {
	return find(v.State.Keys, func(k *registry.Key) bool { return k.AccessKey == accessKey })
}

func (v *view) KeyCount(user string) int {
	if u := v.User(user); u != nil {
		return len(u.Keys)
	}
	return 0
}

// KeysOff counts the keys that are turned off: Users' summary.
func (v *view) KeysOff() int {
	n := 0
	for _, k := range v.State.Keys {
		if k.Off {
			n++
		}
	}
	return n
}

// Reach names the buckets a key of user can be given access to.
func (v *view) Reach(user string) []string {
	var names []string
	for _, b := range v.State.Buckets {
		if v.State.OnSpace(user, b) {
			names = append(names, b.Name)
		}
	}
	return names
}

// BucketKeys counts the keys of user that reach the bucket. One that is turned off reaches none.
func (v *view) BucketKeys(user, bucket string) int {
	u, b := v.User(user), v.Bucket(bucket)
	if u == nil || b == nil {
		return 0
	}
	n := 0
	for _, k := range u.Keys {
		if !k.Off && v.State.Level(k, b.Bucket) != "" {
			n++
		}
	}
	return n
}

// accessForm is what a key's Access fields show: reach is "all", "some" or "none"; every the
// level under "all", and levels each bucket's under "some". An empty level shows the first
// option, read and write.
type accessForm struct {
	Reach  string
	Every  registry.Level
	Levels map[string]registry.Level
}

// bucketField is the form field of a bucket's level under "some".
const bucketField = "b."

// AccessForm is the Access fields of a key (nil: a new key), as the refused form had them, or
// else as the key has them.
func (v *view) AccessForm(k *registry.Key) accessForm {
	switch {
	case v.Posted && v.Q.Has("reach"):
		return accessForm{v.Q.Get("reach"), registry.Level(v.Q.Get("every")), bucketLevels(v.Q)}
	case k == nil:
		return accessForm{Reach: "all"}
	case k.Access.Every != "":
		return accessForm{Reach: "all", Every: k.Access.Every}
	case len(k.Access.Buckets) == 0:
		return accessForm{Reach: "none"}
	}
	return accessForm{Reach: "some", Levels: k.Access.Buckets}
}

// bucketLevels reads the level each bucket's field gives, leaving out No access.
func bucketLevels(f url.Values) map[string]registry.Level {
	levels := map[string]registry.Level{}
	for name := range f {
		if bucket, ok := strings.CutPrefix(name, bucketField); ok && f.Get(name) != "" {
			levels[bucket] = registry.Level(f.Get(name))
		}
	}
	return levels
}

// accessFromForm reads a key's Access fields. Without them, as the API, it is full access.
func accessFromForm(f url.Values) (registry.Access, error) {
	switch f.Get("reach") {
	case "", "all":
		return registry.Access{Every: cmp.Or(registry.Level(f.Get("every")), registry.FullAccess.Every)}, nil
	case "none":
		return registry.Access{}, nil
	case "some":
		a := registry.Access{Buckets: bucketLevels(f)}
		if len(a.Buckets) == 0 {
			return registry.Access{}, refuse("Give the key read only or read and write in at least one bucket, or pick No bucket.")
		}
		return a, nil
	}
	return registry.Access{}, refuse("Pick where the key has access.")
}

// Ticked reports whether a user's box in the space panel is ticked: as the
// refused form had it, or else as the space has it. A refused removal is the
// confirm's form, not the panel's.
func (v *view) Ticked(user string, member bool) bool {
	if v.Posted && !v.Q.Has("remove") {
		return slices.Contains(v.Q["users"], user)
	}
	return member
}

// console answers a page, or a form posted from one. do makes the change and
// returns the query of the page to go to next, or nil to show this page.
func (s *server) console(page string, do func(*http.Request, *view) (url.Values, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := &view{Path: Path, Page: page, Q: url.Values{}}
		for _, p := range pages {
			if p.Name == page {
				v.Title, v.Here = p.Title, Path+p.Path
			}
		}
		code := http.StatusOK
		admin, err := s.isAdmin(r)
		switch {
		case err != nil:
		case !admin && do != nil:
			code = http.StatusUnauthorized
		case !admin:
		case do == nil:
			v.Q = r.URL.Query()
		default:
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err = r.ParseForm(); err != nil {
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					err = httpError{http.StatusRequestEntityTooLarge, sentence("The form is larger than 1 MiB. Remove what is not needed, then send it again.")}
					break
				}
				err = httpError{http.StatusBadRequest, sentence("The form could not be read: %w. Reload the page, then send it again.", err)}
				break
			}
			next, doErr := do(r, v)
			if doErr == nil && next != nil {
				if in := r.PostForm.Get("in"); in != "" { // Buckets' space filter
					next.Set("in", in)
				}
				http.Redirect(w, r, v.Here+"?"+next.Encode(), http.StatusSeeOther)
				return
			}
			if doErr != nil {
				v.Q, v.Posted, v.Err, code = r.PostForm, true, doErr.Error(), status(doErr)
			}
		}
		if err == nil && admin {
			v.Admin = true
			err = s.fill(r, v)
		}
		if err != nil {
			v.Error, code = err.Error(), status(err)
		}
		if v.Admin {
			// The page first, so that a refusal no panel or dialog showed goes to the page banner.
			var body strings.Builder
			if err := consoleTemplate.ExecuteTemplate(&body, v.Page, v); err != nil {
				slog.Warn("write page failed", slog.Any("err", err))
			}
			v.Body = template.HTML(body.String())
			if v.Err != "" && !v.errShown {
				v.Error = strings.TrimPrefix(v.Error+"; "+v.Err, "; ")
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The NAS's desktop shows the console in a frame. No other site may.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'self'")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		if err := consoleTemplate.ExecuteTemplate(w, "layout", v); err != nil {
			slog.Warn("write page failed", slog.Any("err", err))
		}
	}
}

// fill reads what the page shows: the registry, the gateway's closed
// buckets, and from the NAS what the open panel needs.
func (s *server) fill(r *http.Request, v *view) error {
	ctx := r.Context()
	v.Region, v.StateDir, v.Version, v.S3Version = s.s3.Region, s.stateDir, s.version, s.s3Version
	// The NAS's own address, not the browser's host: the console may be opened through a proxy
	// that does not pass S3 on. Without one the pages say so; the endpoints stay empty.
	if host, err := s.nas.LANAddress(); err != nil {
		slog.Warn("NAS network address not found", slog.Any("err", err))
	} else {
		v.Endpoint = s.s3.Scheme + "://" + net.JoinHostPort(host, s.s3.Port)
		if s.s3.HTTPPort != "" {
			v.HTTPEndpoint = "http://" + net.JoinHostPort(host, s.s3.HTTPPort)
		}
		if s.s3.MetricsPort != "" {
			v.Metrics = "http://" + net.JoinHostPort(cmp.Or(s.s3.MetricsHost, host), s.s3.MetricsPort) + "/metrics"
		}
	}
	if s.s3.CertFile != "" {
		v.CertURL = Path + "/certificate"
	}
	if msg, ok := results[v.Q.Get("done")]; ok {
		v.Result = strings.ReplaceAll(msg, "{name}", v.Q.Get("name"))
	}

	v.LastUsed = s.lastUsed()
	if v.Page == "overview" || v.Page == "activity" {
		v.Activity = s.history.List()
	}
	if v.Page == "backup" || v.Page == "overview" {
		v.LastBackup = s.lastBackup()
	}
	v.State = s.stateWithoutSecrets()
	for _, sp := range v.State.Spaces {
		view := spaceView{Space: sp}
		// Only these two pages show it. While the share is away there is nothing to show.
		if v.Page == "overview" || v.Page == "spaces" {
			if real, err := realDir(sp.Path); err == nil {
				view.NFS = s.writableOverNFS(real)
				if used, free, fs, err := usage(real); err == nil {
					view.Used, view.Free, view.used, view.free, view.fs = size(used), size(free), used, free, fs
				}
			}
		}
		v.Spaces = append(v.Spaces, view)
	}
	closed := s.closed()
	for _, b := range v.State.Buckets {
		bv := bucketView{Bucket: b, URL: v.Endpoint + "/" + b.Name, Closed: closed[b.Name]}
		// The registry keeps a space while it has buckets, but a hand-written one may not have it.
		if sp := v.Space(b.Space); sp != nil {
			sp.Buckets = append(sp.Buckets, b.Name)
			bv.Path, bv.Users = filepath.Join(sp.Path, b.Dir), sp.Users
			if bv.Closed != "" {
				sp.NotServed++
			}
		}
		v.Buckets = append(v.Buckets, bv)
		if bv.Closed != "" {
			v.NotServed++
		}
	}
	if v.Page == "overview" {
		for _, sp := range v.Spaces {
			seg := find(v.Map, func(m *mapSegment) bool { return sp.Used != "" && m.Used != "" && m.fs == sp.fs })
			if seg == nil {
				v.Map = append(v.Map, mapSegment{Used: sp.Used, Free: sp.Free, Fill: sp.used, Size: sp.used + sp.free, fs: sp.fs})
				seg = &v.Map[len(v.Map)-1]
			}
			seg.Names = append(seg.Names, sp.Name)
			for _, b := range sp.Buckets {
				if closed[b] != "" {
					seg.NotServed++
				}
			}
		}
	}
	names := map[string]bool{}
	for _, sp := range v.State.Spaces {
		for _, u := range sp.Users {
			names[u] = true
		}
	}
	for _, k := range v.State.Keys {
		names[k.User] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		u := userView{Name: name}
		// A lookup can be a child process on the NAS, so only the pages that show the answer ask.
		if v.Page == "overview" || v.Page == "users" {
			if _, err := s.nas.LookupUser(ctx, name); errors.Is(err, platform.ErrUserNotFound) {
				u.Missing = true
				v.Missing++
			} else if err != nil {
				return sentence("The NAS could not look up the user %s: %w. Try again.", name, err)
			}
		}
		for _, sp := range v.State.Spaces {
			if slices.Contains(sp.Users, name) {
				u.Spaces = append(u.Spaces, sp.Name)
			}
		}
		for _, k := range v.State.Keys {
			if k.User == name {
				u.Keys = append(u.Keys, k)
			}
		}
		v.Users = append(v.Users, u)
	}

	switch q := v.Q; {
	case v.Page == "spaces" && q.Has("new"):
		shares, err := s.shares(ctx)
		if err != nil {
			return err
		}
		accounts, err := s.accounts(ctx)
		if err != nil {
			return err
		}
		v.Accounts = accounts
		var taken []shareView
		for _, sh := range shares {
			view := shareView{Share: sh}
			if i := slices.IndexFunc(v.State.Spaces, func(sp registry.Space) bool { return sp.Path == sh.Path }); i >= 0 {
				view.Note = "Not available: already the space " + v.State.Spaces[i].Name
			} else if err := s.checkSpaceDir(sh.Path); err != nil {
				view.Note = "Not available: " + err.Error()
			}
			if view.Taken = view.Note != ""; view.Taken {
				taken = append(taken, view)
				continue
			}
			real, _ := realDir(sh.Path) // checkSpaceDir found it
			view.NFS = s.writableOverNFS(real)
			if _, free, _, err := usage(real); err == nil {
				view.Free = size(free)
			}
			v.Shares = append(v.Shares, view)
		}
		v.Shares = append(v.Shares, taken...)
		if sh := v.Share(q.Get("share")); sh != nil && !sh.Taken {
			if v.Folders, err = s.folders(sh.Path); err != nil {
				v.FolderErr = err.Error()
			}
		}
	case v.Page == "backup" && q.Has("set"):
		shares, err := s.shares(ctx)
		if err != nil {
			return err
		}
		// Opened to change the backup, the form starts as it is; the password field stays empty.
		// saved names its folder as the list does, or by its path when no share holds it now.
		var saved string
		var savedShare platform.Share
		if b := v.State.Backup; b != nil {
			saved = b.Folder
			for _, sh := range shares {
				if rel, err := filepath.Rel(sh.Path, b.Folder); err == nil && filepath.IsLocal(rel) {
					saved, savedShare = path.Join(sh.Name, rel), sh
				}
			}
			if !v.Posted || !q.Has("folder") {
				q.Set("folder", saved)
				q.Set("keep", strconv.Itoa(b.Keep))
			}
		}
		if !q.Has("keep") {
			q.Set("keep", "30")
		}
		// Every folder the change would accept, at the top of each share that is there: "<share>"
		// is the whole share. One list, so no request carries the password but its POST.
		for _, sh := range shares {
			dirs, err := s.folders(sh.Path)
			if err != nil {
				continue // away, or not readable: the share has nothing to offer now
			}
			for _, d := range append([]string{""}, dirs...) {
				if s.checkBackupFolder(v.State, sh.Path, filepath.Join(sh.Path, d)) == nil {
					v.Folders = append(v.Folders, path.Join(sh.Name, d))
				}
			}
		}
		// The saved folder, and the one picked in a refused form, are in the list even when they are
		// not among those: with neither selected, the browser would send the first folder.
		v.Away = map[string]bool{}
		if saved != "" && !slices.Contains(v.Folders, saved) {
			v.Folders = slices.Insert(v.Folders, 0, saved)
			// One below a share's top is never among them, and may still be there.
			_, err := s.folders(savedShare.Path)
			v.Away[saved] = err != nil || s.checkBackupFolder(v.State, savedShare.Path, v.State.Backup.Folder) != nil
		}
		if pick := q.Get("folder"); v.Posted && pick != "" && !slices.Contains(v.Folders, pick) {
			v.Folders = slices.Insert(v.Folders, 0, pick)
			v.Away[pick] = true
		}
	case v.Page == "spaces" && q.Has("edit"), v.Page == "users" && q.Has("add"):
		accounts, err := s.accounts(ctx)
		v.Accounts = accounts
		return err
	case v.Page == "buckets" && q.Has("new"):
		if q.Get("space") == "" && len(v.State.Spaces) > 0 {
			q.Set("space", v.State.Spaces[0].Name)
		}
		if sp, ok := v.State.Space(q.Get("space")); ok {
			dirs, err := s.folders(sp.Path)
			if err != nil {
				v.FolderErr = err.Error()
			}
			// Only the folders the change would accept.
			for _, d := range dirs {
				if s.checkBucketFolder(v.State, sp, d) == nil {
					v.Folders = append(v.Folders, d)
				}
			}
		}
	}
	return nil
}

// shares are the NAS's shares.
func (s *server) shares(ctx context.Context) ([]platform.Share, error) {
	shares, err := s.nas.Shares(ctx)
	if err != nil {
		return nil, sentence("The NAS could not list its shares: %w. Try again.", err)
	}
	return shares, nil
}

// accounts are the names of the NAS's user accounts.
func (s *server) accounts(ctx context.Context) ([]string, error) {
	accounts, err := s.nas.Accounts(ctx)
	if err != nil {
		return nil, sentence("The NAS could not list its user accounts: %w. Try again.", err)
	}
	return accounts, nil
}

func (s *server) writableOverNFS(dir string) bool {
	nfs, err := s.nas.WritableOverNFS(dir)
	if err != nil {
		slog.Warn("cannot tell whether a directory is exported over NFS", slog.String("dir", dir), slog.Any("err", err))
	}
	return nfs
}

// folders lists the folders at the top of dir, without the NAS's own. The
// names read before an error come back with it.
func (s *server) folders(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if e.IsDir() && !slices.Contains(s.nas.ReservedDirs(), e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names, err
}

// usage reads the filesystem of dir: the bytes in it, the bytes it can still
// take, and its ID. On the NAS each share is a ZFS dataset of its own, so
// this is the share's accounting, with no walk of its files.
func usage(dir string) (used, free uint64, fs syscall.Fsid, err error) {
	var st syscall.Statfs_t
	err = syscall.Statfs(dir, &st)
	unit := uint64(st.Frsize) // what the counts are in; 512 on the NAS's ZFS (statvfs)
	return (st.Blocks - st.Bfree) * unit, st.Bavail * unit, st.Fsid, err
}

// size is n bytes in decimal units as the NAS shows them.
func size(b uint64) string {
	n, unit := float64(b), 0
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	// The unit and the decimal follow the value as printed, so 999,999 is 1.0 MB, not 1000 KB.
	for math.Round(n) >= 1000 && unit < len(units)-1 {
		n /= 1000
		unit++
	}
	if math.Round(n*10) < 100 && unit > 0 {
		return fmt.Sprintf("%.1f %s", n, units[unit])
	}
	return fmt.Sprintf("%.0f %s", n, units[unit])
}

func done(code, name string) url.Values { return url.Values{"done": {code}, "name": {name}} }

func refuse(format string, args ...any) error {
	return httpError{http.StatusBadRequest, sentence(format, args...)}
}

// registerSpace registers a share of the NAS, or a folder at its top.
func (s *server) registerSpace(r *http.Request, _ *view) (url.Values, error) {
	f := r.PostForm
	shares, err := s.shares(r.Context())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(shares, func(sh platform.Share) bool { return sh.Name == f.Get("share") })
	if i < 0 {
		return nil, refuse("Pick a share.")
	}
	folder := f.Get("folder")
	if folder != "" && !filepath.IsLocal(folder) {
		return nil, refuse("The folder %s is not inside the share. Pick one from the list.", folder)
	}
	name := strings.TrimSpace(f.Get("name"))
	if name == "" {
		name = strings.ToLower(shares[i].Name)
	}
	if err := s.addSpace(registry.Space{Name: name, Path: filepath.Join(shares[i].Path, folder), Users: f["users"]}); err != nil {
		return nil, err
	}
	return done("space-registered", name), nil
}

func (s *server) saveSpaceUsers(r *http.Request, _ *view) (url.Values, error) {
	name := r.PostForm.Get("edit")
	if err := s.setSpaceUsers(name, r.PostForm["users"]); err != nil {
		return nil, err
	}
	return done("space-saved", name), nil
}

func (s *server) removeSpace(r *http.Request, _ *view) (url.Values, error) {
	name := r.PostForm.Get("remove")
	if err := s.unregisterSpace(name); err != nil {
		return nil, err
	}
	return done("space-removed", name), nil
}

func (s *server) createBucket(r *http.Request, _ *view) (url.Values, error) {
	f := r.PostForm
	b := registry.Bucket{Name: strings.TrimSpace(f.Get("name")), Space: f.Get("space"), Dir: f.Get("folder")}
	// The dialog's choice of a new folder; a folder's name is one path segment, so never this.
	made := b.Dir == "/new"
	var dir string
	if made {
		if err := registry.CheckBucketName(b.Name); err != nil {
			return nil, err
		}
		sp, ok := s.reg.State().Space(b.Space)
		if !ok {
			return nil, registry.NoSpace(b.Space)
		}
		space, err := realDir(sp.Path)
		if err != nil {
			return nil, err
		}
		b.Dir = b.Name
		dir = filepath.Join(space, b.Dir)
		// Not chowned: the share's inherited ACL decides who reaches it over SMB; S3 access does not depend on it.
		if err := os.Mkdir(dir, 0o770); errors.Is(err, os.ErrExist) {
			return nil, refuse("A folder or file named %s is already in the space %s. If it is a free folder, pick it from the list.", b.Name, b.Space)
		} else if err != nil {
			return nil, err
		}
	}
	if err := s.addBucket(b); err != nil {
		// A change saved but not applied keeps the bucket, and so its folder.
		if made && !slices.Contains(s.reg.State().Buckets, b) {
			if rmErr := os.Remove(dir); rmErr != nil {
				err = sentence("%w The new folder %s could not be removed: %v.", err, dir, rmErr)
			}
		}
		return nil, err
	}
	// The list must show the new bucket: a filter on another space ends here.
	if f.Get("in") != b.Space {
		f.Del("in")
	}
	return done("bucket-created", b.Name), nil
}

func (s *server) removeBucket(r *http.Request, _ *view) (url.Values, error) {
	name := r.PostForm.Get("remove")
	if err := s.unregisterBucket(name); err != nil {
		return nil, err
	}
	return done("bucket-removed", name), nil
}

// addUser puts a NAS user on the lists of the ticked spaces.
func (s *server) addUser(r *http.Request, _ *view) (url.Values, error) {
	f := r.PostForm
	name := strings.TrimSpace(f.Get("name"))
	if name == "" {
		name = f.Get("account")
	}
	switch {
	case name == "":
		return nil, refuse("Pick an account, or type a name.")
	case len(f["spaces"]) == 0:
		return nil, refuse("Tick at least one space.")
	}
	if err := s.userExists(r.Context(), name); err != nil {
		return nil, err
	}
	err := s.change(func() (string, error) {
		added, err := s.reg.AddUser(name, f["spaces"])
		switch len(added) {
		case 0:
			return "User " + name + " saved, with no change", err
		case 1:
			return fmt.Sprintf("User %s added to the space %s", name, added[0]), err
		}
		return fmt.Sprintf("User %s added to the spaces %s", name, strings.Join(added, ", ")), err
	})
	if err != nil {
		return nil, err
	}
	if f.Has("firstkey") {
		// The Create key panel takes the place of the Add NAS user panel: it does not animate in again.
		return url.Values{"key": {name}, "still": {"1"}}, nil
	}
	return done("user-added", name), nil
}

func (s *server) removeUser(r *http.Request, _ *view) (url.Values, error) {
	name := r.PostForm.Get("remove")
	if err := s.change(func() (string, error) {
		return "User " + name + " removed from every space, and its keys revoked", s.reg.RemoveUser(name)
	}); err != nil {
		return nil, err
	}
	return done("user-removed", name), nil
}

// newKey answers with the page itself, so the secret is in no URL and on no later page.
func (s *server) newKey(r *http.Request, v *view) (url.Values, error) {
	a, err := accessFromForm(r.PostForm)
	if err != nil {
		v.ErrField = "reach"
		return nil, err
	}
	label := strings.TrimSpace(r.PostForm.Get("label"))
	if err := registry.CheckLabel(label); err != nil {
		v.ErrField = "label"
		return nil, err
	}
	key, err := s.createKey(r.Context(), r.PostForm.Get("key"), label, a)
	if key.AccessKey == "" {
		return nil, err
	}
	// The key is saved, so its secret is shown even when applying the change failed.
	if err != nil {
		v.Err = err.Error()
	}
	v.NewKey = &key
	return nil, nil
}

// showSecret shows a key's secret again in the New key panel, as the answer to the POST like newKey,
// so it is in no URL and on no later page. Every time is recorded, the secret never.
func (s *server) showSecret(r *http.Request, v *view) (url.Values, error) {
	accessKey := r.PostForm.Get("show")
	k, ok := s.reg.Key(accessKey)
	if !ok {
		return nil, registry.NoKey(accessKey)
	}
	s.history.Add(fmt.Sprintf("Secret of the key %s of %s shown.", keyName(k), k.User))
	v.NewKey, v.Shown = &k, true
	return nil, nil
}

// saveKeyAccess changes what a key may do where, and goes back to its user's panel.
func (s *server) saveKeyAccess(r *http.Request, _ *view) (url.Values, error) {
	accessKey := r.PostForm.Get("access")
	a, err := accessFromForm(r.PostForm)
	if err != nil {
		return nil, err
	}
	k, _ := s.reg.Key(accessKey) // an unknown key is setKeyAccess's to refuse
	if err := s.setKeyAccess(accessKey, a); err != nil {
		return nil, err
	}
	next := done("key-access-saved", keyName(k))
	next.Set("user", k.User)
	next.Set("still", "1")
	return next, nil
}

// turnKey turns a key off, or on again, and goes back to its user's panel.
func (s *server) turnKey(r *http.Request, _ *view) (url.Values, error) {
	accessKey, off := r.PostForm.Get("key"), r.PostForm.Get("off") == "1"
	k, _ := s.reg.Key(accessKey) // an unknown key is setKeyOff's to refuse
	if err := s.setKeyOff(accessKey, off); err != nil {
		return nil, err
	}
	next := done("key-on", keyName(k))
	if off {
		next = done("key-off", keyName(k))
	}
	next.Set("user", k.User)
	next.Set("still", "1")
	return next, nil
}

func (s *server) revokeKey(r *http.Request, _ *view) (url.Values, error) {
	accessKey := r.PostForm.Get("revoke")
	name := accessKey
	if k, ok := s.reg.Key(accessKey); ok {
		name = keyName(k)
	}
	if err := s.revoke(accessKey); err != nil {
		return nil, err
	}
	next := done("key-revoked", name)
	// Back in the user's panel the key is gone from its list. The panel was open: it does not animate in again.
	if user := r.PostForm.Get("user"); user != "" {
		next.Set("user", user)
		next.Set("still", "1")
	}
	return next, nil
}

// retry tries the buckets that are not served again, as a change does.
func (s *server) retry(r *http.Request, _ *view) (url.Values, error) {
	// Not a change of the state, so not recorded; a bucket served again is recorded by the gateway.
	s.changeMu.Lock()
	err := s.apply()
	s.changeMu.Unlock()
	if err != nil {
		return nil, sentence("Retried, but %w. Fix that, then Retry again.", err)
	}
	// Back in the bucket's panel its state says how it went. The panel was open: it does not animate in again.
	if bucket := r.PostForm.Get("edit"); bucket != "" {
		return url.Values{"edit": {bucket}, "still": {"1"}}, nil
	}
	if len(s.closed()) > 0 {
		return url.Values{"done": {"still-closed"}}, nil
	}
	return url.Values{"done": {"retried"}}, nil
}

// checkBackupFolder refuses a folder the backups cannot go to: one that is not there, leads out of
// its share through a link, overlaps the app's state, or is in a bucket's folder, where the
// backups would be served over S3.
func (s *server) checkBackupFolder(state registry.State, share, dir string) error {
	realShare, err := realDir(share)
	if err != nil {
		return err
	}
	folder, err := realDir(dir)
	if err != nil {
		return err
	}
	if !within(realShare, folder) {
		return sentence("The folder %s leads out of the share, to %s. Pick another folder.", dir, folder)
	}
	if err := s.outsideState(folder); err != nil {
		return err
	}
	for _, b := range state.Buckets {
		sp, ok := state.Space(b.Space)
		if !ok {
			continue // a hand-written registry's bucket on no space: its folder is nowhere
		}
		bucketFolder, err := realDir(filepath.Join(sp.Path, b.Dir))
		if err != nil {
			continue // its share is not there now
		}
		if within(bucketFolder, folder) {
			return sentence("The folder %s is in the folder of the bucket %s, so the backups would be served over S3. Pick another folder.", dir, b.Name)
		}
	}
	return nil
}

// setBackup turns the backup on, or changes it. A refusal about one field is shown under it. On a
// change, two empty password fields keep the one saved.
func (s *server) setBackup(r *http.Request, v *view) (url.Values, error) {
	f := r.PostForm
	at := func(field string, err error) (url.Values, error) {
		v.ErrField = field
		return nil, err
	}
	was := s.reg.State().Backup
	password := f.Get("password")
	switch {
	case password == "" && f.Get("confirm") == "" && was != nil:
		password = was.Password
	case password != f.Get("confirm"):
		return at("confirm", refuse("The two passwords differ. Type the same password in both."))
	default:
		if err := registry.CheckBackupPassword(password); err != nil {
			return at("password", err)
		}
	}
	shareName, folder, _ := strings.Cut(f.Get("folder"), "/")
	shares, err := s.shares(r.Context())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(shares, func(sh platform.Share) bool { return sh.Name == shareName })
	if i < 0 {
		if pick := f.Get("folder"); pick != "" {
			return at("folder", refuse("The folder %s is not there now: the NAS has no share that holds it. Pick another folder, or bring its share back.", pick))
		}
		return at("folder", refuse("Pick a folder."))
	}
	if folder != "" && !filepath.IsLocal(folder) {
		return at("folder", refuse("The folder %s is not inside the share. Pick one from the list.", folder))
	}
	dir := filepath.Join(shares[i].Path, folder)
	keep, _ := strconv.Atoi(strings.TrimSpace(f.Get("keep"))) // not a number is 0 or ±MaxInt: refused as out of range
	if err := registry.CheckBackupKeep(keep); err != nil {
		return at("keep", err)
	}
	next := url.Values{"done": {"backup-set"}}
	err = s.change(func() (string, error) {
		// Read again under the change lock: the folder is checked against the buckets saved now, and
		// the password compared with the one saved now.
		state := s.reg.State()
		if err := s.checkBackupFolder(state, shares[i].Path, dir); err != nil {
			v.ErrField = "folder"
			return "", badRequest(err)
		}
		// The saved folder is in the form even while its share cannot be listed: it is not saved again then.
		if old := state.Backup; old != nil && old.Folder == dir {
			if _, err := s.folders(shares[i].Path); err != nil {
				v.ErrField = "folder"
				return "", refuse("The folder %s is not there now: its share cannot be read: %w. Pick another folder, or bring its share back.", dir, err)
			}
		}
		did := fmt.Sprintf("Backup set up: into %s, keeping the %s", dir, kept(keep))
		if old := state.Backup; old != nil {
			did, next = fmt.Sprintf("Backup changed: into %s, keeping the %s", dir, kept(keep)), url.Values{"done": {"backup-saved"}}
			if old.Password != password {
				did += "; password changed"
			}
		}
		return did, s.reg.SetBackup(registry.Backup{Folder: dir, Password: password, Keep: keep})
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

func (s *server) turnOffBackup(*http.Request, *view) (url.Values, error) {
	if err := s.change(func() (string, error) { return "Backup turned off", s.reg.ClearBackup() }); err != nil {
		return nil, err
	}
	return url.Values{"done": {"backup-off"}}, nil
}
