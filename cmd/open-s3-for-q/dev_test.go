package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// devSite is a site with believable data on every page of the admin console.
func devSite(t *testing.T) *site {
	t.Helper()
	s := newSite(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{
		"admin", "alice", "app-svc", "backup-svc", "bob", "carol", "ci-runner", "dave", "erin", "frank",
		"grace", "heidi", "ivan", "judy", "ken", "laura", "logs-svc", "metrics-svc", "mike", "tester",
	} {
		s.nas.SetUser(localUser(name))
	}

	// 50 shares: 2 served by another object server, 1 that is away, 6 that become spaces, the rest free.
	root := t.TempDir()
	names := []string{"Apps", "Archive", "Backups", "Books", "Camera", "CI", "Containers", "Docs", "Downloads", "HomeAssistant",
		"ISOs", "Lab", "Media", "Metrics", "Music", "Objects-HDD", "Objects-SSD", "Photos", "Public", "Registry",
		"Scans", "Scratch", "Software", "Surveillance", "Temp", "USBDisk1", "Video", "VMs", "Web", "Work"}
	for i := 1; len(names) < 50; i++ {
		names = append(names, fmt.Sprintf("Team-%02d", i))
	}
	for _, name := range names {
		path := filepath.Join(root, name)
		s.nas.ShareList = append(s.nas.ShareList, platform.Share{Name: name, Path: path})
		if name == "USBDisk1" {
			continue // not mounted
		}
		for _, dir := range []string{"archive", "backups", "data", "exports", "incoming"} {
			must(os.MkdirAll(filepath.Join(path, dir), 0o755))
		}
	}
	for _, name := range []string{"Objects-HDD", "Objects-SSD"} {
		must(syscall.Setxattr(filepath.Join(root, name), platform.OtherS3AppAttr, []byte("{}"), 0))
	}
	// A space and a free share that NFS clients can write.
	for _, name := range []string{"Registry", "Lab"} {
		nfs, err := filepath.EvalSymlinks(filepath.Join(root, name))
		must(err)
		s.nas.NFS = append(s.nas.NFS, nfs)
	}

	for _, sp := range []registry.Space{
		{Name: "metrics", Path: filepath.Join(root, "Metrics"), Users: []string{"metrics-svc", "logs-svc"}},
		{Name: "backups", Path: filepath.Join(root, "Backups"), Users: []string{"metrics-svc", "backup-svc", "frank"}},
		{Name: "registry", Path: filepath.Join(root, "Registry"), Users: []string{"ci-runner"}},
		{Name: "apps", Path: filepath.Join(root, "Apps"), Users: []string{"app-svc", "erin"}},
		{Name: "scratch", Path: filepath.Join(root, "Scratch"), Users: []string{"tester", "old-ci", "alice", "bob", "carol"}},
		{Name: "media", Path: filepath.Join(root, "Media"), Users: []string{"alice"}},
	} {
		must(s.reg.AddSpace(sp))
	}
	for _, b := range []registry.Bucket{
		{Name: "metrics-store", Space: "metrics", Dir: "metrics"}, {Name: "log-chunks", Space: "metrics", Dir: "logs"},
		{Name: "traces", Space: "metrics", Dir: "traces"}, {Name: "db-backups", Space: "backups", Dir: "db"},
		{Name: "cluster-backups", Space: "backups", Dir: "cluster"}, {Name: "image-cache", Space: "registry", Dir: "images"},
		{Name: "app-events", Space: "apps", Dir: "events"}, {Name: "documents", Space: "apps", Dir: "documents"},
		{Name: "compat", Space: "scratch", Dir: "compat"}, {Name: "photos", Space: "media", Dir: "photos"},
	} {
		must(s.reg.AddBucket(b))
		if b.Name == "image-cache" {
			continue // its folder is missing, so it is not served
		}
		sp, _ := s.reg.State().Space(b.Space)
		must(os.MkdirAll(filepath.Join(sp.Path, b.Dir), 0o755))
	}
	// Backup on, to a free folder of a space's share; the server writes the first one at its start.
	must(s.reg.SetBackup(registry.Backup{Folder: filepath.Join(root, "Backups", "archive"), Password: "dev server backup", Keep: 30}))

	// Every key but those of old-ci and alice was used, the newest use a few minutes ago.
	now := time.Now().Truncate(time.Minute)
	used := map[string]time.Time{}
	for i, k := range [][2]string{
		{"metrics-svc", "metrics"}, {"backup-svc", "db backups"}, {"ci-runner", "image mirror"}, {"app-svc", "app events"},
		{"tester", "compat tests"}, {"old-ci", ""}, {"logs-svc", "log writer"}, {"alice", "laptop"},
	} {
		key, err := s.reg.CreateKey(k[0], k[1], registry.FullAccess)
		must(err)
		if k[0] != "old-ci" && k[0] != "alice" {
			used[key.AccessKey] = now.Add(-time.Duration(i*i*97+3) * time.Minute)
		}
	}
	data, err := json.Marshal(used)
	must(err)
	must(os.WriteFile(filepath.Join(s.stateDir, "last-used.json"), data, 0o600))

	// Activity of the last two weeks, oldest first, as the file holds it.
	f, err := os.Create(filepath.Join(s.stateDir, "activity.jsonl"))
	must(err)
	enc := json.NewEncoder(f)
	for i, text := range []string{
		"Space metrics registered, at " + filepath.Join(root, "Metrics") + ".",
		"Bucket metrics-store created, on the folder metrics of the space metrics.",
		"Bucket log-chunks created, on the folder logs of the space metrics.",
		"Key \"metrics\" created for metrics-svc.",
		"Users of the space metrics changed: added logs-svc.",
		"Key \"log writer\" created for logs-svc.",
		"Space registry registered, at " + filepath.Join(root, "Registry") + ".",
		"Bucket image-cache created, on the folder images of the space registry.",
		"Key \"image mirror\" created for ci-runner.",
		"User alice added to the space scratch.",
		"Key \"old laptop\" of alice revoked.",
		"Key \"laptop\" created for alice.",
		"Users of the space scratch changed: added bob, carol; removed dave.",
	} {
		must(enc.Encode(activity.Entry{Time: now.Add(-time.Duration(13-i) * 23 * time.Hour), Text: text}))
	}
	must(f.Close())
	return s
}

// TestDevServer is a way to look at the admin console off the NAS: it serves
// it on OS3Q_DEV_LISTEN with believable data, the browser already logged in as
// an administrator, until interrupted.
//
//	OS3Q_DEV_LISTEN=127.0.0.1:7099 go test -v -run '^TestDevServer$' -timeout 0 ./cmd/open-s3-for-q
func TestDevServer(t *testing.T) {
	addr := os.Getenv("OS3Q_DEV_LISTEN")
	if addr == "" {
		t.Skip("set OS3Q_DEV_LISTEN to serve the console")
	}
	s := devSite(t)

	// As the package runs it: HTTPS, plain HTTP beside it, and metrics.
	gw, plain := startTLSGateway(t, s, "-metrics-listen", freePort)
	target, err := url.Parse("http://" + gw.admin)
	if err != nil {
		t.Fatal(err)
	}
	// The browser needs no NAS session: every request gets the administrator's.
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host
		pr.Out.AddCookie(&http.Cookie{Name: "NAS_SID", Value: adminSID})
	}}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without it, the answer to a form post is sometimes cut short: the server reads what is
		// left of the request's body before it answers, while the proxy may still be reading it.
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			t.Error(err)
		}
		proxy.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }() // it ends with Close
	defer srv.Close()

	fmt.Printf("admin console: http://%s%s/\nS3: https://%s and http://%s\n", addr, admin.Path, gw.addr, plain.addr)
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}
