package platform

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// userCacheTTL bounds how long a removed user's keys keep working. One getent
// call took about 0.5 ms on a NAS (measured before public release) and the
// gateway asks on every request, so users found are kept.
const userCacheTTL = 30 * time.Second

// QNAP is the Platform for a QNAP NAS running QuTS hero.
type QNAP struct {
	mu    sync.Mutex
	users map[string]cachedUser
}

type cachedUser struct {
	user    User
	expires time.Time
}

// LookupUser asks getent, so local and domain users both resolve. A static
// binary cannot load the NSS modules itself.
func (q *QNAP) LookupUser(ctx context.Context, name string) (User, error) {
	q.mu.Lock()
	c, ok := q.users[name]
	q.mu.Unlock()
	if ok && !time.Now().After(c.expires) {
		return c.user, nil
	}
	u, found, err := getentPasswd(ctx, name)
	if err != nil {
		return User{}, err // a failed lookup is not cached
	}
	if !found {
		// Not cached either: the admin may make the user in QTS and try again at once.
		return User{}, ErrUserNotFound
	}
	q.mu.Lock()
	if q.users == nil {
		q.users = map[string]cachedUser{}
	}
	q.users[name] = cachedUser{user: u, expires: time.Now().Add(userCacheTTL)}
	q.mu.Unlock()
	return u, nil
}

// ReservedDirs is the recycle bin and the snapshot staging directory that the
// NAS keeps at the top of every share. Neither is a bucket.
func (q *QNAP) ReservedDirs() []string { return []string{"@Recycle", "@Recently-Snapshot"} }

// exportsFile is the NAS's export table. A variable so a test can use a temp file.
var exportsFile = "/etc/exports"

// WritableOverNFS reads the NAS's export table, which QTS writes and everyone may read.
func (q *QNAP) WritableOverNFS(dir string) (bool, error) {
	exports, err := os.ReadFile(exportsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // NFS was never set up
	}
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(writableExports(string(exports)), func(exported string) bool {
		return overlaps(exported, dir)
	}), nil
}

// writableExports returns the directories that an exports file gives to at
// least one client read-write. A line is: "<path>" client(options) client(options) ...
func writableExports(exports string) []string {
	var dirs []string
	for line := range strings.Lines(exports) {
		line = strings.TrimSpace(line)
		path, clients, ok := strings.Cut(strings.TrimPrefix(line, `"`), `" `)
		if !ok || !strings.HasPrefix(line, `"`) {
			continue
		}
		for _, client := range strings.Fields(clients) {
			_, options, _ := strings.Cut(strings.TrimSuffix(client, ")"), "(")
			if slices.Contains(strings.Split(options, ","), "rw") {
				dirs = append(dirs, path)
				break
			}
		}
	}
	return dirs
}

// overlaps reports whether one directory is the other or inside it.
func overlaps(a, b string) bool {
	in := func(dir, path string) bool {
		rel, err := filepath.Rel(dir, path)
		return err == nil && filepath.IsLocal(rel)
	}
	return in(a, b) || in(b, a)
}

// loginCGI is the QTS login program. A variable so a test can put a stand-in there.
var loginCGI = "/home/httpd/cgi-bin/authLogin.cgi"

// AdminSession asks the QTS login program about a session ID. It runs the
// program as a CGI child process, the way the web server runs it: the form on
// standard input, its type and length in the environment, and the program's
// own directory as the working directory. Tried on QuTS hero h6.0.2.
//
// Only root gets a true answer from the program. Not as root it answers "not
// passed" with an error message; that is an error here, never "no session".
func (q *QNAP) AdminSession(ctx context.Context, sid string) (bool, error) {
	if sid == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	form := url.Values{"sid": {sid}, "service": {"100"}}.Encode()
	cmd := exec.CommandContext(ctx, loginCGI)
	cmd.Dir = filepath.Dir(loginCGI)
	cmd.Stdin = strings.NewReader(form)
	cmd.Env = []string{
		"CONTENT_TYPE=application/x-www-form-urlencoded; charset=UTF-8",
		"CONTENT_LENGTH=" + strconv.Itoa(len(form)),
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	detail := strings.TrimSpace(stderr.String())
	if detail != "" {
		detail = "; " + detail
	}
	if err != nil {
		return false, fmt.Errorf("run %s: %w%s", loginCGI, err, detail)
	}
	answer := string(out)
	passed, ok := loginField(answer, "authPassed")
	if !ok {
		return false, fmt.Errorf("%s gave an answer without authPassed (%d bytes)", loginCGI, len(out))
	}
	if passed != "1" {
		if msg, ok := loginField(answer, "authMessage"); ok {
			return false, fmt.Errorf("%s could not check the session: %s%s", loginCGI, msg, detail)
		}
		return false, nil
	}
	admin, _ := loginField(answer, "isAdmin")
	return admin == "1", nil
}

// loginField returns the text of one field of the login program's answer.
// The answer is header lines and then XML whose values may be in CDATA; this
// reads it the way the trial on the NAS did, without assuming more of its form.
func loginField(answer, field string) (string, bool) {
	m := regexp.MustCompile(`<` + field + `>\s*(?:<!\[CDATA\[)?([^<\]]*)`).FindStringSubmatch(answer)
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[1]), true
}

// shareRoot is where the NAS links its shared folders. A variable so a test can use a temp directory.
var shareRoot = "/share"

// Shares lists the links in the share root that lead to a folder of a volume.
// On QuTS hero h6.0.2 (`ls -l /share`) a shared folder is such
// a link, with a relative target <volume>_DATA/<folder>, for example
// "Public -> ZFS2_DATA/Public". The root also holds the volumes' own
// directories, a Time Machine link to a hidden folder, and links to cloud
// mounts that lead elsewhere. On h6.0.3, 2026-12-25, one NAS, all this finds is
// in the NAS's own list (`user_cmd -s`), which also has a Time Machine folder,
// cloud mounts and names with no link in the share root.
func (q *QNAP) Shares(context.Context) ([]Share, error) {
	root, err := filepath.EvalSymlinks(shareRoot)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(shareRoot) // sorted by name
	if err != nil {
		return nil, err
	}
	var shares []Share
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(shareRoot, e.Name())
		target, err := filepath.EvalSymlinks(link)
		if err != nil {
			continue // a link that leads nowhere is not a share
		}
		volume := filepath.Dir(target)
		if info, err := os.Stat(target); err != nil || !info.IsDir() ||
			filepath.Dir(volume) != root || !strings.HasSuffix(filepath.Base(volume), "_DATA") ||
			strings.HasPrefix(filepath.Base(target), ".") {
			continue
		}
		shares = append(shares, Share{Name: e.Name(), Path: link})
	}
	return shares, nil
}

// Accounts lists the members of the group everyone. On QuTS hero h6.0.2
// (`getent group everyone`) that is admin and every account an
// administrator made, without guest or httpdusr. It can hold other accounts:
// on h6.0.3, 2026-12-25, a system account (uid 34) and an app's own account
// (uid 307), which the NAS's own user list (`user_cmd -u`) leaves out. Domain
// users are not in it (inferred).
func (q *QNAP) Accounts(ctx context.Context) ([]string, error) {
	out, found, err := getent(ctx, "group", "everyone")
	if err != nil || !found {
		return nil, err
	}
	return groupMembers(out)
}

// LANAddress is the source address the kernel picks for the default route: a UDP
// socket "connected" to an address off the LAN (192.0.2.1, documentation only,
// RFC 5737) is bound to it, and connecting a UDP socket sends nothing.
func (q *QNAP) LANAddress() (string, error) {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String(), nil
}

// groupMembers returns the sorted member names of one line of getent group.
func groupMembers(line string) ([]string, error) {
	fields := strings.Split(strings.TrimSpace(line), ":")
	if len(fields) != 4 {
		return nil, fmt.Errorf("getent group: unexpected output %q", line)
	}
	members := strings.FieldsFunc(fields[3], func(r rune) bool { return r == ',' })
	slices.Sort(members)
	return members, nil
}

// getentProgram is the program getent calls. A variable so a test can put a stand-in there.
var getentProgram = "getent"

// getent looks up one key in one database; found is false when there is no such key.
func getent(ctx context.Context, db, key string) (out string, found bool, err error) {
	b, err := exec.CommandContext(ctx, getentProgram, db, key).Output()
	exit, isExit := errors.AsType[*exec.ExitError](err)
	if isExit && exit.ExitCode() == 2 { // getent: key not found
		return "", false, nil
	}
	if err != nil {
		var detail string
		if isExit {
			if msg := strings.TrimSpace(string(exit.Stderr)); msg != "" {
				detail = "; " + msg // an ExitError prints only the exit status
			}
		}
		return "", false, fmt.Errorf("getent %s %q: %w%s", db, key, err, detail)
	}
	return string(b), true, nil
}

// getentPasswd reports found=false for a name that is not a user.
func getentPasswd(ctx context.Context, name string) (u User, found bool, err error) {
	// These can never be user names, and the first would be read as an option.
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, ":\n\x00") {
		return User{}, false, nil
	}
	out, found, err := getent(ctx, "passwd", name)
	if err != nil || !found {
		return User{}, false, err
	}
	fields := strings.Split(strings.TrimSpace(out), ":")
	if len(fields) < 4 {
		return User{}, false, fmt.Errorf("getent passwd %q: unexpected output %q", name, out)
	}
	// getent reads an all-digit key as a uid and returns that user instead.
	if fields[0] != name {
		return User{}, false, nil
	}
	uid, err := strconv.Atoi(fields[2])
	if err != nil {
		return User{}, false, fmt.Errorf("getent passwd %q: uid %q: %w", name, fields[2], err)
	}
	gid, err := strconv.Atoi(fields[3])
	if err != nil {
		return User{}, false, fmt.Errorf("getent passwd %q: gid %q: %w", name, fields[3], err)
	}
	return User{Name: name, UID: uid, GID: gid}, true, nil
}
