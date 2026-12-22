// Package admin is the administrator's HTTP API and web console: the changes to
// spaces, buckets, access lists and access keys. It has no login of its own:
// it is reached through the NAS's web server, and a request counts as an
// administrator's when it carries the cookie of an administrator's session
// there. The console is pages rendered here, with plain HTML forms. It knows
// nothing about S3; after every change it calls the apply function it was
// given, which brings the running gateway in line with the registry.
package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// Path is where the API and the page live. The NAS's web server passes this
// path on to us with the path kept, so it cannot be "/".
const Path = "/open-s3-for-q"

// sessionCookies are the names under which the NAS's web interface keeps its
// session ID in the browser.
var sessionCookies = []string{"NAS_SID", "QTS_SSID"}

// BackupResult is how the last backup of the state directory went, for the console to show.
type BackupResult struct {
	Time   time.Time
	Folder string // where it went, which is not the folder set now once that is changed
	File   string // its name in Folder; empty when it was not written
	Err    error
}

// S3 is how clients reach the S3 side, for the console to show.
type S3 struct {
	Scheme string // http or https
	Port   string
	// HTTPPort is the plain-HTTP port served beside an https Scheme, for clients that reach
	// the NAS by IP, which no CA certificate names; empty when there is none.
	HTTPPort string
	Region   string
	// CertFile holds the certificate the HTTPS port presents, which the console gives clients as
	// their CA bundle; empty without TLS.
	CertFile string
	// MetricsPort serves Prometheus metrics; empty when they are off. MetricsHost is the one
	// address it is on; empty when it is on them all.
	MetricsHost, MetricsPort string
}

type server struct {
	reg      *registry.Registry
	nas      platform.Platform
	stateDir string
	apply    func() error
	// backupNow asks for a backup of the state; lastBackup says how the last one went, nil before the first.
	backupNow  func()
	lastBackup func() *BackupResult
	closed     func() map[string]string
	lastUsed   func() map[string]time.Time
	history    *activity.Log
	s3         S3

	version, s3Version string // of this build and of the versitygw in it

	changeMu sync.Mutex // one change at a time, so apply sees the states in order
}

// New returns the admin API and console. stateDir is the app's own directory,
// which no space or bucket may overlap. apply is called after every saved
// change, and backupNow too; lastBackup says how the last backup went; closed names each bucket
// that is not served, and why; lastUsed says when each access key was last used. Every change is
// recorded in history.
func New(reg *registry.Registry, nas platform.Platform, stateDir string, apply func() error, backupNow func(), lastBackup func() *BackupResult, closed func() map[string]string, lastUsed func() map[string]time.Time, history *activity.Log, s3 S3) http.Handler {
	s := &server{reg: reg, nas: nas, stateDir: stateDir, apply: apply, backupNow: backupNow, lastBackup: lastBackup, closed: closed, lastUsed: lastUsed, history: history, s3: s3, version: "unknown", s3Version: "unknown"}
	if info, ok := debug.ReadBuildInfo(); ok {
		s.version = info.Main.Version
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && (s.version == "" || s.version == "(devel)") {
				s.version = "revision " + setting.Value
			}
		}
		for _, dep := range info.Deps {
			if dep.Path == "github.com/versity/versitygw" {
				s.s3Version = dep.Version
			}
		}
	}
	mux := http.NewServeMux()
	for pattern, h := range map[string]func(*http.Request) (any, error){
		"GET /api/v1/state": func(*http.Request) (any, error) { return s.stateWithoutSecrets(), nil },
		"POST /api/v1/spaces": func(r *http.Request) (any, error) {
			var sp registry.Space
			if err := read(r, &sp); err != nil {
				return nil, err
			}
			return nil, s.addSpace(sp)
		},
		"PUT /api/v1/spaces/{name}/users": func(r *http.Request) (any, error) {
			var in struct {
				Users []string `json:"users"`
			}
			if err := read(r, &in); err != nil {
				return nil, err
			}
			if in.Users == nil {
				return nil, refuse(`The request has no "users". Send the whole list of the space's users; an empty list takes every user off.`)
			}
			return nil, s.setSpaceUsers(r.PathValue("name"), in.Users)
		},
		"DELETE /api/v1/spaces/{name}": func(r *http.Request) (any, error) {
			return nil, s.unregisterSpace(r.PathValue("name"))
		},
		"POST /api/v1/buckets": func(r *http.Request) (any, error) {
			var b registry.Bucket
			if err := read(r, &b); err != nil {
				return nil, err
			}
			return nil, s.addBucket(b)
		},
		"DELETE /api/v1/buckets/{name}": func(r *http.Request) (any, error) {
			return nil, s.unregisterBucket(r.PathValue("name"))
		},
		// The answer is the new key, secret included: the only time the API shows it. So a key saved
		// but not applied is answered too, with the failure as its warning.
		"POST /api/v1/keys": func(r *http.Request) (any, error) {
			var in struct {
				User   string           `json:"user"`
				Label  string           `json:"label"`
				Access *registry.Access `json:"access"` // nil: full access
			}
			if err := read(r, &in); err != nil {
				return nil, err
			}
			access := registry.FullAccess
			if in.Access != nil {
				access = *in.Access
			}
			key, err := s.createKey(r.Context(), in.User, in.Label, access)
			if key.AccessKey == "" {
				return nil, err
			}
			out := struct {
				registry.Key
				Warning string `json:"warning,omitempty"`
			}{Key: key}
			if err != nil {
				out.Warning = err.Error()
			}
			return out, nil
		},
		"PUT /api/v1/keys/{access_key}/access": func(r *http.Request) (any, error) {
			var a registry.Access
			if err := read(r, &a); err != nil {
				return nil, err
			}
			return nil, s.setKeyAccess(r.PathValue("access_key"), a)
		},
		"PUT /api/v1/keys/{access_key}/off": func(r *http.Request) (any, error) {
			var in struct {
				Off *bool `json:"off"`
			}
			if err := read(r, &in); err != nil {
				return nil, err
			}
			if in.Off == nil {
				return nil, refuse(`The request has no "off". Send true to turn the key off, or false to turn it on.`)
			}
			return nil, s.setKeyOff(r.PathValue("access_key"), *in.Off)
		},
		"DELETE /api/v1/keys/{access_key}": func(r *http.Request) (any, error) {
			return nil, s.revoke(r.PathValue("access_key"))
		},
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			admin, err := s.isAdmin(r)
			var out any
			switch {
			case err != nil:
			case !admin:
				err = httpError{http.StatusUnauthorized, sentence("Log in to the NAS as an administrator first.")}
			default:
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				out, err = h(r)
			}
			respond(w, out, err)
		})
	}
	// The stylesheet and the script hold no data, so they need no session. The browser keeps each file,
	// but asks every time whether it is still the one here, so it never uses one from before an upgrade.
	static := http.FileServerFS(files)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		if data, err := files.ReadFile(strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
			w.Header().Set("Cache-Control", "no-cache")
		}
		static.ServeHTTP(w, r)
	})
	if s.s3.CertFile != "" {
		mux.HandleFunc("GET /certificate", s.certificate)
	}
	for _, p := range pages {
		pattern := "GET " + p.Path
		if p.Path == "/" {
			pattern = "GET /{$}"
		}
		mux.HandleFunc(pattern, s.console(p.Name, nil))
	}
	// Each form of the console posts to one of these; a refused form shows its page again.
	for pattern, a := range map[string]struct {
		page string
		do   func(*http.Request, *view) (url.Values, error)
	}{
		"POST /retry":          {"overview", s.retry},
		"POST /buckets/retry":  {"buckets", s.retry},
		"POST /buckets":        {"buckets", s.createBucket},
		"POST /buckets/remove": {"buckets", s.removeBucket},
		"POST /spaces":         {"spaces", s.registerSpace},
		"POST /spaces/users":   {"spaces", s.saveSpaceUsers},
		"POST /spaces/remove":  {"spaces", s.removeSpace},
		"POST /users":          {"users", s.addUser},
		"POST /users/remove":   {"users", s.removeUser},
		"POST /keys":           {"users", s.newKey},
		"POST /keys/revoke":    {"users", s.revokeKey},
		"POST /keys/access":    {"users", s.saveKeyAccess},
		"POST /keys/off":       {"users", s.turnKey},
		"POST /keys/show":      {"users", s.showSecret},
		"POST /backup":         {"backup", s.setBackup},
		"POST /backup/off":     {"backup", s.turnOffBackup},
	} {
		mux.HandleFunc(pattern, s.console(a.page, a.do))
	}
	// The session is a cookie, so a page on another site must not be able to make changes with it.
	protected := http.NewCrossOriginProtection().Handler(http.StripPrefix(Path, mux))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The check compares the page's origin with the host the request names, and the NAS's
		// web server names us, not itself. It says which host the browser asked for: the first
		// entry, since each proxy on the way appends its own.
		if first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ","); strings.TrimSpace(first) != "" {
			r.Host = strings.TrimSpace(first)
		}
		if r.URL.Path == Path {
			http.Redirect(w, r, Path+"/", http.StatusSeeOther)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

// httpError is an error with the status the client gets. Without one, the
// registry's own refusals are 400 and 404, and anything else is our failure (500).
type httpError struct {
	status int
	err    error
}

func (e httpError) Error() string { return e.err.Error() }

// badRequest is err as a refusal of what the request asked for, unless it has a status of its own:
// a failure of ours, found while the request was checked.
func badRequest(err error) error {
	if _, ok := errors.AsType[httpError](err); ok {
		return err
	}
	return httpError{http.StatusBadRequest, err}
}

func status(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if he, ok := errors.AsType[httpError](err); ok {
		return he.status
	}
	if errors.Is(err, registry.ErrNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, registry.ErrInvalid) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// sentence is an error the console shows the owner as it is: a capital first and a full stop last,
// unlike Go's own error style, so its format is not a literal of fmt.Errorf.
func sentence(format string, args ...any) error { return fmt.Errorf(format, args...) }

// certificate gives the certificate the HTTPS port presents, as the file a client takes as its CA
// bundle. Only its CERTIFICATE blocks: a file that holds the private key too must not give it away.
func (s *server) certificate(w http.ResponseWriter, r *http.Request) {
	admin, err := s.isAdmin(r)
	var data []byte
	if err == nil && !admin {
		err = httpError{http.StatusUnauthorized, sentence("Log in to the NAS as an administrator first.")}
	}
	if err == nil {
		data, err = os.ReadFile(s.s3.CertFile)
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	var certs []byte
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			certs = append(certs, pem.EncodeToMemory(block)...)
		}
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="nas-s3.pem"`)
	if _, err := w.Write(certs); err != nil {
		slog.Warn("write certificate failed", slog.Any("err", err))
	}
}

// respond answers an API client with JSON.
func respond(w http.ResponseWriter, out any, err error) {
	if err != nil {
		out = map[string]string{"error": err.Error()}
	} else if out == nil {
		out = struct{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status(err))
	if err := json.NewEncoder(w).Encode(out); err != nil {
		slog.Warn("write response failed", slog.Any("err", err))
	}
}

// read decodes the request body, one small JSON object with known fields, into a struct. The
// handler's wrapper has capped the body.
func read(r *http.Request, into any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(into)
	if err == nil {
		if err = dec.Decode(&struct{}{}); errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			err = errors.New("more than one JSON value")
		}
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return httpError{http.StatusRequestEntityTooLarge, errors.New("request body: larger than 1 MiB")}
	}
	return httpError{http.StatusBadRequest, fmt.Errorf("request body: %w", err)}
}

// isAdmin reports whether the request carries the session of a NAS
// administrator. Every request asks the NAS: a session that ended there has
// ended here.
func (s *server) isAdmin(r *http.Request) (bool, error) {
	tried := ""
	for _, name := range sessionCookies {
		c, err := r.Cookie(name)
		if err != nil || c.Value == tried {
			continue
		}
		tried = c.Value
		ok, err := s.nas.AdminSession(r.Context(), c.Value)
		if err != nil {
			// The client is not logged in yet: the login program's error, its stderr included, stays in the log.
			slog.Error("NAS session check failed", slog.Any("err", err))
			return false, sentence("The NAS could not check the login session. The app's log has the reason.")
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// stateWithoutSecrets is the registry's state with every key's secret and the backup's password emptied.
func (s *server) stateWithoutSecrets() registry.State {
	st := s.reg.State()
	for i := range st.Keys {
		st.Keys[i].SecretKey = ""
	}
	if st.Backup != nil {
		st.Backup.Password = ""
	}
	return st
}

// change makes one saved change, applies it to the running gateway and
// records it. edit returns what it did, in a sentence without the full stop.
func (s *server) change(edit func() (string, error)) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	did, err := edit()
	if err != nil {
		return err
	}
	s.backupNow() // the change is saved, whether or not it can be applied
	// A bucket that was already closed is not this change's failure; apply leaves it out.
	if err := s.apply(); err != nil {
		s.history.Add(fmt.Sprintf("%s; saved, but not applied to the running gateway: %v.", did, err))
		return sentence("The change is saved, but not yet in effect: %w. Fix that, then Retry.", err)
	}
	s.history.Add(did + ".")
	return nil
}

func (s *server) addSpace(sp registry.Space) error {
	if err := s.checkSpaceDir(sp.Path); err != nil {
		return badRequest(err)
	}
	return s.change(func() (string, error) {
		return fmt.Sprintf("Space %s registered, at %s", sp.Name, sp.Path), s.reg.AddSpace(sp)
	})
}

// setSpaceUsers replaces a space's access list, and records who was added and who removed.
func (s *server) setSpaceUsers(space string, users []string) error {
	return s.change(func() (string, error) {
		old, _ := s.reg.State().Space(space) // an unknown space is SetSpaceUsers's to refuse
		var added, removed []string
		for _, u := range users {
			if !slices.Contains(old.Users, u) && !slices.Contains(added, u) {
				added = append(added, u)
			}
		}
		for _, u := range old.Users {
			if !slices.Contains(users, u) {
				removed = append(removed, u)
			}
		}
		did := "Users of the space " + space + " saved, with no change"
		if len(added)+len(removed) > 0 {
			var parts []string
			if len(added) > 0 {
				parts = append(parts, "added "+strings.Join(added, ", "))
			}
			if len(removed) > 0 {
				parts = append(parts, "removed "+strings.Join(removed, ", "))
			}
			did = "Users of the space " + space + " changed: " + strings.Join(parts, "; ")
		}
		return did, s.reg.SetSpaceUsers(space, users)
	})
}

func (s *server) unregisterSpace(name string) error {
	return s.change(func() (string, error) { return "Space " + name + " removed", s.reg.RemoveSpace(name) })
}

func (s *server) unregisterBucket(name string) error {
	return s.change(func() (string, error) { return "Bucket " + name + " removed", s.reg.RemoveBucket(name) })
}

func (s *server) revoke(accessKey string) error {
	return s.change(func() (string, error) {
		k, _ := s.reg.Key(accessKey) // an unknown key is DeleteKey's to refuse
		return fmt.Sprintf("Key %s of %s revoked", keyName(k), k.User), s.reg.DeleteKey(accessKey)
	})
}

// setKeyAccess replaces what a key may do where, and records the old access and the new.
func (s *server) setKeyAccess(accessKey string, a registry.Access) error {
	return s.change(func() (string, error) {
		k, _ := s.reg.Key(accessKey) // an unknown key is SetKeyAccess's to refuse
		if err := s.reg.SetKeyAccess(accessKey, a); err != nil {
			return "", err
		}
		now, _ := s.reg.Key(accessKey)
		return fmt.Sprintf("Access of the key %s of %s changed from %s to %s", keyName(k), k.User, k.Access, now.Access), nil
	})
}

// setKeyOff turns a key off, or on again, and records it.
func (s *server) setKeyOff(accessKey string, off bool) error {
	return s.change(func() (string, error) {
		k, _ := s.reg.Key(accessKey) // an unknown key is SetKeyOff's to refuse
		turned := "on"
		if off {
			turned = "off"
		}
		return fmt.Sprintf("Key %s of %s turned %s", keyName(k), k.User, turned), s.reg.SetKeyOff(accessKey, off)
	})
}

// keyName names a key in the activity log without giving it away: by its
// label, or else by the start of its access key.
func keyName(k registry.Key) string {
	if k.Label != "" {
		return fmt.Sprintf("%q", k.Label)
	}
	return k.AccessKey[:min(4, len(k.AccessKey))] + "…"
}

// checkSpaceDir refuses a directory that cannot be a space: one that is not
// there, overlaps the app's state, or is in a share the NAS vendor's own S3 app serves.
func (s *server) checkSpaceDir(dir string) error {
	real, err := realDir(dir)
	if err != nil {
		return err
	}
	if err := s.outsideState(real); err != nil {
		return err
	}
	// Two servers on the same files would each see the other's leftovers. A bucket's folder is
	// inside its space, so the space is checked.
	used, err := platform.ServedByOtherS3App(real)
	if err != nil {
		return err
	}
	if used {
		return sentence("QuObjects serves this share. Migrate it first; then it can be served here.")
	}
	return nil
}

// addBucket registers a folder that already exists. The console may have just
// made it for this bucket; the API never makes one.
func (s *server) addBucket(b registry.Bucket) error {
	return s.change(func() (string, error) {
		// Checked under the change lock, against what the change before saved.
		state := s.reg.State()
		// An unknown space is AddBucket's to refuse.
		if space, ok := state.Space(b.Space); ok {
			if err := s.checkBucketFolder(state, space, b.Dir); err != nil {
				return "", badRequest(err)
			}
		}
		return fmt.Sprintf("Bucket %s created, on the folder %s of the space %s", b.Name, b.Dir, b.Space), s.reg.AddBucket(b)
	})
}

// checkBucketFolder refuses a folder that would give a bucket's users more
// than the folder: one that leaves its share through a link, reaches the
// app's state, shares files with another bucket, whose access list may differ,
// or overlaps the backup folder.
func (s *server) checkBucketFolder(state registry.State, space registry.Space, dir string) error {
	share, err := realDir(space.Path)
	if err != nil {
		return err
	}
	folder, err := realDir(filepath.Join(space.Path, dir))
	if err != nil {
		return err
	}
	if !within(share, folder) {
		return sentence("The folder %s leads out of the share, to %s. Pick another folder.", dir, folder)
	}
	if err := s.outsideState(folder); err != nil {
		return err
	}
	for _, other := range state.Buckets {
		otherSpace, ok := state.Space(other.Space)
		if !ok {
			continue // a hand-written registry's bucket on no space: its folder is nowhere
		}
		otherFolder, err := realDir(filepath.Join(otherSpace.Path, other.Dir))
		if err != nil {
			continue // its share is not there now; it holds no files to share
		}
		if within(otherFolder, folder) || within(folder, otherFolder) {
			return sentence("The folder %s overlaps the folder of the bucket %s. Pick another folder.", folder, other.Name)
		}
	}
	// The backups hold every secret: a bucket on their folder would serve them over S3.
	if state.Backup != nil {
		if backups, err := realDir(state.Backup.Folder); err == nil && (within(backups, folder) || within(folder, backups)) {
			return sentence("The folder %s overlaps the backup folder %s. Pick another folder.", folder, backups)
		}
	}
	return nil
}

// outsideState refuses a directory that holds, or is in, the app's state
// directory: the registry there has every secret key.
func (s *server) outsideState(dir string) error {
	state, err := realDir(s.stateDir)
	if err != nil {
		return httpError{http.StatusInternalServerError, err}
	}
	if within(dir, state) || within(state, dir) {
		return sentence("The folder %s overlaps the app's own state, which holds every secret key. Pick another folder.", dir)
	}
	return nil
}

// within reports whether path is dir or under it. Both are real paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// createKey returns the new key, secret included.
func (s *server) createKey(ctx context.Context, user, label string, a registry.Access) (registry.Key, error) {
	if err := s.userExists(ctx, user); err != nil {
		return registry.Key{}, err
	}
	var key registry.Key
	err := s.change(func() (string, error) {
		var err error
		key, err = s.reg.CreateKey(user, label, a)
		did := fmt.Sprintf("Key %s created for %s", keyName(key), user)
		if key.Access.Every != registry.FullAccess.Every {
			did += ", with " + key.Access.String()
		}
		return did, err
	})
	return key, err
}

// userExists refuses a name that is not a user on the NAS.
func (s *server) userExists(ctx context.Context, name string) error {
	if _, err := s.nas.LookupUser(ctx, name); errors.Is(err, platform.ErrUserNotFound) {
		return refuse("No NAS user is named %s. Check the name, or make the account in the QTS Control Panel first.", name)
	} else if err != nil {
		return sentence("The NAS could not look up the user %s: %w. Try again.", name, err)
	}
	return nil
}

// realDir returns the path of an existing directory with every link resolved.
func realDir(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", sentence("The folder %s does not exist.", path)
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", sentence("The path %s is a file, not a folder.", path)
	}
	return real, nil
}
