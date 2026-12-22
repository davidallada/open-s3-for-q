// Command open-s3-for-q serves S3 over a directory of buckets by embedding versitygw.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/activity"
	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/backup"
	"github.com/davidallada/open-s3-for-q/internal/gateway"
	"github.com/davidallada/open-s3-for-q/internal/identity"
	"github.com/davidallada/open-s3-for-q/internal/metrics"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
	"github.com/versity/versitygw/auth"
	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/embedgw"
	"github.com/versity/versitygw/s3api"
	"github.com/versity/versitygw/s3api/middlewares"
)

// region is the one region the S3 side answers for.
const region = "us-east-1"

// reopenEvery is how often closed buckets are tried again. A variable so a test can shorten it.
var reopenEvery = 30 * time.Second

// sweepEvery is how often abandoned multipart uploads are looked for. A variable so a test can shorten it.
var sweepEvery = time.Hour

// backupEvery is how often the state is backed up when no change asks for it first. A variable so a test can shorten it.
var backupEvery = 24 * time.Hour

// writeBackup is backup.Write. A variable so a test can make the prune after the write fail.
var writeBackup = backup.Write

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, &platform.QNAP{}); err != nil {
		fmt.Fprintln(os.Stderr, "open-s3-for-q:", err)
		os.Exit(1)
	}
}

// run serves until ctx is cancelled. Secrets come from the environment so they never appear in argv.
// The root key is the administrator's; every other access key belongs to a NAS user.
func run(ctx context.Context, args []string, getenv func(string) string, nas platform.Platform) error {
	fs := flag.NewFlagSet("open-s3-for-q", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "directory for the app's own state, readable by root only (required)")
	listen := fs.String("listen", ":7070", "S3 listen address, host:port or :port")
	adminListen := fs.String("admin-listen", "", "console and admin API listen address, 127.0.0.1:port behind the NAS's web server; empty means neither")
	tlsCert := fs.String("tls-cert", "", "TLS certificate file; with -tls-key, serve S3 over HTTPS")
	tlsKey := fs.String("tls-key", "", "TLS private key file")
	listenHTTP := fs.String("listen-http", "", "second S3 listen address, plain HTTP, beside HTTPS on -listen; empty means none")
	metricsListen := fs.String("metrics-listen", "", "Prometheus metrics listen address, plain HTTP with GET /metrics only; empty means no metrics")
	pprofListen := fs.String("pprof-listen", "", "Go profiling (net/http/pprof) listen address, 127.0.0.1:port; empty means none")
	// docs/architecture.md section 2 says why a day.
	abortAfter := fs.Duration("abort-uploads-after", 24*time.Hour, "abort a multipart upload that no part has reached for this long; 0 never aborts")
	fs.SetOutput(io.Discard) // Parse would print the error that main prints
	if err := fs.Parse(args); err != nil {
		fs.SetOutput(os.Stderr)
		fs.Usage()
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		// Parse stops at the first word that is no flag, so every flag after it would be ignored.
		return fmt.Errorf("unexpected argument %q: every setting is a flag that starts with \"-\"", fs.Arg(0))
	}
	if *stateDir == "" {
		return errors.New("-state-dir is required")
	}
	var plainPort string
	if *listenHTTP != "" {
		if *tlsCert == "" {
			return errors.New("-listen-http needs -tls-cert and -tls-key: without them -listen is plain HTTP already")
		}
		var err error
		if _, plainPort, err = net.SplitHostPort(*listenHTTP); err != nil {
			return fmt.Errorf("-listen-http %q: %w", *listenHTTP, err)
		}
	}
	var metricsHost, metricsPort string
	if *metricsListen != "" {
		var err error
		if metricsHost, metricsPort, err = net.SplitHostPort(*metricsListen); err != nil {
			return fmt.Errorf("-metrics-listen %q: %w", *metricsListen, err)
		}
		if net.ParseIP(metricsHost).IsUnspecified() {
			metricsHost = "" // 0.0.0.0 or ::, every address, as when none is given
		}
	}
	// The backend changes the working directory, so relative paths are fixed now.
	for _, path := range []*string{stateDir, tlsCert, tlsKey} {
		if *path != "" {
			abs, err := filepath.Abs(*path)
			if err != nil {
				return err
			}
			*path = abs
		}
	}
	access, secret := getenv("OS3Q_ROOT_ACCESS_KEY"), getenv("OS3Q_ROOT_SECRET_KEY")
	if access == "" || secret == "" {
		return errors.New("OS3Q_ROOT_ACCESS_KEY and OS3Q_ROOT_SECRET_KEY must be set")
	}

	state, err := lockState(*stateDir)
	if err != nil {
		return err
	}
	defer state.Close() // last, when nothing writes there any more
	reg, err := registry.Open(filepath.Join(*stateDir, "registry.json"))
	if err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	history, err := activity.Open(filepath.Join(*stateDir, "activity.jsonl"))
	if err != nil {
		return fmt.Errorf("open activity log: %w", err)
	}
	gw, err := gateway.Open(*stateDir, access, nas.ReservedDirs(), history.Add)
	if err != nil {
		return err
	}
	// Not cancelled by a stop: the console answers while the transfers under way finish, and on a
	// cancelled context every bucket would fail to apply and be closed under them. Closing the
	// backend meanwhile does not disturb an apply: posix's Shutdown only closes an fd of its own.
	apply := func() error { return gw.Apply(context.WithoutCancel(ctx), reg.State) }
	_ = apply() // Apply reports each bucket it closes; the others are served

	// When each key was last used is kept apart from the registry, which holds the secrets and
	// is not rewritten on S3 traffic. Losing it loses only those times.
	ids := identity.New(reg, nas, filepath.Join(*stateDir, "last-used.json"))
	defer ids.Save()

	// A backup is asked for at start and after every change; one asked for while one is asked for already is the same backup.
	backupNow := make(chan struct{}, 1)
	requestBackup := func() {
		select {
		case backupNow <- struct{}{}:
		default:
		}
	}
	requestBackup()
	var lastBackup atomic.Pointer[admin.BackupResult]

	// every runs f every d, and at once when wake fires. The loops are stopped and waited for on
	// every return, so the process does not exit halfway through a backup or removing an upload.
	bg, stopBg := context.WithCancel(ctx)
	var loops sync.WaitGroup
	defer func() { stopBg(); loops.Wait() }()
	every := func(d time.Duration, wake <-chan struct{}, f func()) {
		loops.Go(func() {
			tick := time.NewTicker(d)
			defer tick.Stop()
			for {
				select {
				case <-bg.Done():
					return
				case <-tick.C:
				case <-wake:
				}
				f()
			}
		})
	}

	// A bucket is closed while its share is away (not mounted yet at boot, locked). Nothing
	// tells us when the share is back, so closed buckets are tried again on a timer, as is a
	// removed or moved bucket whose link could not be removed, and a backup that wrote nothing,
	// since its folder is in a share too. One that wrote its file and failed to prune is not.
	every(reopenEvery, nil, func() {
		if gw.Closed() != nil {
			_ = apply()
		}
		if b := lastBackup.Load(); b != nil && b.File == "" && b.Err != nil {
			requestBackup()
		}
	})
	every(time.Minute, nil, ids.Save)

	serving := make(chan struct{}) // closed once every S3 port is open
	if *adminListen != "" {
		// The admin API trusts the NAS's session cookie and speaks plain HTTP. On another
		// address a browser would send that cookie to it in clear.
		if host, _, err := net.SplitHostPort(*adminListen); err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("-admin-listen %q: must be a loopback address with a port, such as 127.0.0.1:7071", *adminListen)
		}
		// For the service script and for monitoring; they need no login. Until the S3 ports are open
		// the start can still fail, so neither says ok before that.
		mux := http.NewServeMux()
		okWhen := func(problem func() error) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				err := errors.New("starting: S3 is not served yet")
				select {
				case <-serving:
					err = problem()
				default:
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
					return
				}
				fmt.Fprintln(w, "ok")
			}
		}
		mux.HandleFunc("GET /healthz", okWhen(func() error { return nil }))
		mux.HandleFunc("GET /readyz", okWhen(gw.Closed))
		_, port, err := net.SplitHostPort(*listen)
		if err != nil {
			return fmt.Errorf("-listen %q: %w", *listen, err)
		}
		scheme := "http"
		if *tlsCert != "" {
			scheme = "https"
		}
		mux.Handle("/", admin.New(reg, nas, *stateDir, apply, requestBackup, lastBackup.Load, gw.ClosedBuckets, ids.LastUsed, history, admin.S3{Scheme: scheme, Port: port, HTTPPort: plainPort, Region: region, CertFile: *tlsCert, MetricsHost: metricsHost, MetricsPort: metricsPort}))
		// Plain HTTP: browsers reach it through the NAS's web server, which has the certificate.
		srv, err := serveHTTP(*adminListen, "console and admin API", mux)
		if err != nil {
			return err
		}
		// Close, not Shutdown: Shutdown waits 5 s for every connection a browser opened ahead of
		// need and never used. The registry file cannot be left half written: it is saved by one rename.
		defer srv.Close()
	}

	m := metrics.New()
	if *abortAfter > 0 {
		every(sweepEvery, nil, func() { m.AbortedUploads.Add(float64(gw.AbortAbandoned(bg, *abortAfter))) })
	}
	every(backupEvery, backupNow, func() {
		b := reg.State().Backup
		if b == nil {
			return // off
		}
		file, err := writeBackup(*stateDir, *b)
		prev := lastBackup.Swap(&admin.BackupResult{Time: time.Now(), File: file, Err: err})
		if file != "" {
			m.BackupSuccess.SetToCurrentTime() // also when only the prune after it failed
		}
		if err != nil {
			// Logged once per run of failures: the retry above comes every reopenEvery, and the
			// log is only cut at a start. The Backup page shows the latest error.
			if retry := file == "" && prev != nil && prev.File == "" && prev.Err != nil; !retry {
				slog.Error("backup failed", slog.String("folder", b.Folder), slog.Any("err", err))
			}
			return
		}
		slog.Info("backup written", slog.String("path", filepath.Join(b.Folder, file)))
	})

	// ACLs off: only the generated bucket policies give access. An ACL grant would otherwise add
	// to them (architecture §4), including one written outside S3 to the bucket folder's xattr.
	s3Options := []s3api.Option{s3api.WithDisableACL()}
	if *metricsListen != "" {
		s3Options = append(s3Options, s3api.WithMiddleware("/", m.Observe))
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", m.Handler())
		srv, err := serveHTTP(*metricsListen, "metrics", mux)
		if err != nil {
			return err
		}
		defer srv.Close()
	}

	if *pprofListen != "" {
		// Stacks and command lines are for the administrator on the NAS, not the network.
		if host, _, err := net.SplitHostPort(*pprofListen); err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("-pprof-listen %q: must be a loopback address with a port, such as 127.0.0.1:7075", *pprofListen)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /debug/pprof/", pprof.Index)
		mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		srv, err := serveHTTP(*pprofListen, "profiling", mux)
		if err != nil {
			return err
		}
		defer srv.Close()
	}

	cfg := &embedgw.Config{
		// The plain HTTP port, if any, is open before RunVersityGW opens this server's.
		S3Options:      append(s3Options, s3api.WithOnListen(func() { close(serving) })),
		RootUserAccess: access,
		RootUserSecret: secret,
		Region:         region,
		IAMService:     ids,
		// A user sees the buckets its policies grant, not only buckets it owns; it owns none.
		ListBucketsScope: string(auth.ListBucketsScopeAccessible),
		// No line per request on standard output: the service's log is a file that is only cut
		// at a start, and a registry mirror alone makes tens of thousands of requests a day.
		Quiet: true,
		Ports: []string{*listen},
		// versitygw serves its own admin API on the S3 ports unless it has ports of its own. Nothing
		// here uses it, so it gets a loopback port the kernel picks, off the network, and one
		// connection and request.
		AdminPorts:          []string{"127.0.0.1:0"},
		AdminMaxConnections: 1,
		AdminMaxRequests:    1,
		CertFile:            *tlsCert,
		KeyFile:             *tlsKey,
		// The three limits are required by RunVersityGW; the values are the stock command's defaults.
		MaxConnections:    250000,
		MaxRequests:       100000,
		MultipartMaxParts: 10000,
		// Off by default, which answers every request with Connection: close; it clears fiber's
		// DisableKeepalive (s3api/server.go:148).
		KeepAlive: true,
		// Each TLS object download is copied through one buffer of this size for the lifetime of
		// the request, so it is size times the concurrent downloads. Upstream's default is now
		// 1 MiB (utils.DefaultTLSBodyBufferSize); 256 KiB was the size we measured on the NAS
		// and it keeps the memory per download a quarter of the default.
		TLSBodyBufferSize: 256 << 10,
	}
	be := gw.Backend()
	runCtx, stopRun := context.WithCancelCause(ctx)
	defer stopRun(nil)
	if *listenHTTP != "" {
		// RunVersityGW gives every port in Ports the one certificate and runs once per process, so the
		// plain port is a second server from versitygw's own constructor, on the same backend and IAM.
		// Its options are those RunVersityGW builds from cfg (embedgw.go:871-935); the nil logger, event
		// sender and metrics manager are what RunVersityGW has when cfg sets none of them.
		bound := make(chan struct{})
		plain, err := s3api.New(be, middlewares.RootUserConfig{Access: access, Secret: secret}, region, ids, nil, nil, nil, nil,
			append([]s3api.Option{
				s3api.WithConcurrencyLimiter(cfg.MaxConnections, cfg.MaxRequests),
				s3api.WithMpMaxParts(cfg.MultipartMaxParts),
				s3api.WithQuiet(),
				s3api.WithKeepAlive(),
				s3api.WithListBucketsScope(auth.ListBucketsScopeAccessible),
				s3api.WithOnListen(func() { close(bound) }),
			}, s3Options...)...)
		if err != nil {
			return fmt.Errorf("-listen-http: %w", err)
		}
		served := make(chan error, 1)
		go func() { served <- plain.ServeMultiPort([]string{*listenHTTP}) }()
		select {
		case <-bound:
		case err := <-served:
			return fmt.Errorf("-listen-http: %w", err)
		}
		go func() {
			if err := <-served; err != nil {
				stopRun(fmt.Errorf("-listen-http: %w", err))
			}
		}()
		stopPlain := sync.OnceFunc(func() {
			if err := plain.ShutDown(); err != nil {
				slog.Warn("plain HTTP S3 shut down failed", slog.Any("err", err))
			}
		})
		defer stopPlain()
		// RunVersityGW waits up to 10 s for the transfers on its own port before it gets to stopsFirst.
		// The plain port must not take new requests meanwhile, nor add its own 10 s after them.
		context.AfterFunc(runCtx, stopPlain)
		be = stopsFirst{be, stopPlain}
	}

	if err := embedgw.RunVersityGW(runCtx, be, cfg); err != nil {
		return err
	}
	if cause := context.Cause(runCtx); !errors.Is(cause, context.Canceled) {
		return cause // the plain HTTP server stopped
	}
	return nil
}

// lockState makes the state directory this process's own until the returned file is closed or the
// process ends, however it ends. The start deletes the temp files of uploads that a kill left behind:
// while another server runs on the directory, those are its uploads under way.
func lockState(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another server is running on the state directory %s", dir)
		}
		return nil, fmt.Errorf("lock the state directory %s: %w", dir, err)
	}
	return f, nil
}

// stopsFirst runs stop before the backend shuts down. RunVersityGW shuts the backend down as soon as
// its own server is down (embedgw.go:1390-1416); the plain HTTP server is stopped first so no request
// reaches a backend after its Shutdown. In v1.12.1-0.20261211235622-061dc711f1d3 posix's Shutdown
// only closes an fd nothing else uses (posix.go:749-751).
type stopsFirst struct {
	backend.Backend
	stop func()
}

func (b stopsFirst) Shutdown() {
	b.stop()
	b.Backend.Shutdown()
}

// serveHTTP serves h on addr until the returned server is closed. The address is
// bound before it returns, so one in use stops the start instead of being a log line.
func serveHTTP(addr, name string, h http.Handler) (*http.Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("listener stopped; S3 is still served", slog.String("listener", name), slog.Any("err", err))
		}
	}()
	return srv, nil
}
