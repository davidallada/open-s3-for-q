package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
	"github.com/davidallada/open-s3-for-q/internal/testport"
)

const rootAccess, rootSecret = "testaccess", "testsecret"

// freePort, as the value of a flag passed to launch, has launch give that flag a free address;
// running.listen says which.
const freePort = "free-port"

// running is a running instance of the command.
type running struct {
	addr   string            // S3
	admin  string            // admin API
	listen map[string]string // the address launch gave each freePort flag, by flag name
	ca     *x509.CertPool    // trusts S3's certificate; nil when S3 is plain HTTP
	stop   func()            // shuts it down and waits; also runs at test cleanup
}

func (g running) endpoint() string {
	if g.ca != nil {
		return "https://" + g.addr
	}
	return "http://" + g.addr
}

func (g running) httpClient() *http.Client {
	if g.ca == nil {
		return http.DefaultClient
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: g.ca}}}
}

// client returns an S3 client that signs with the given key.
func (g running) client(access, secret string) *s3.Client {
	o := s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(g.endpoint()),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(access, secret, ""),
	}
	if g.ca != nil {
		o.HTTPClient = g.httpClient()
	}
	return s3.New(o)
}

// startGateway runs the command, with flags added to its own, and waits until it
// answers. Only one gateway may run per process, so a test stops one before it starts the next.
func startGateway(t *testing.T, stateDir string, nas platform.Platform, flags ...string) running {
	t.Helper()
	return launch(t, stateDir, nas, nil, flags...)
}

// launch is startGateway for S3 over plain HTTP (ca nil) or over HTTPS with a certificate ca trusts.
func launch(t *testing.T, stateDir string, nas platform.Platform, ca *x509.CertPool, flags ...string) running {
	t.Helper()
	// A free port stays free only until run binds it, and another process can take it in between
	// (seen on the shared CI runners); then run exits early, and we start it again on other ports.
attempt:
	for try := 1; ; try++ {
		args := append([]string{"-state-dir", stateDir, "-listen", freePort, "-admin-listen", freePort}, flags...)
		listen := map[string]string{}
		for i, a := range args {
			if a == freePort {
				addr, err := testport.Addr()
				if err != nil {
					t.Fatal(err)
				}
				args[i], listen[args[i-1]] = addr, addr
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- run(ctx, args, func(k string) string {
				return map[string]string{"OS3Q_ROOT_ACCESS_KEY": rootAccess, "OS3Q_ROOT_SECRET_KEY": rootSecret}[k]
			}, nas)
		}()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("run returned %v after cancel, want nil", err)
				}
			case <-time.After(15 * time.Second):
				t.Error("run did not return after cancel")
			}
		}
		t.Cleanup(stop)

		gw := running{addr: listen["-listen"], admin: listen["-admin-listen"], listen: listen, ca: ca, stop: stop}
		client := gw.client(rootAccess, rootSecret)
		deadline := time.Now().Add(10 * time.Second)
		for {
			// Bounded: whatever took the port may accept and never answer. One attempt: the SDK's
			// retry backoff would outlast the start, and this loop retries already.
			probe, cancelProbe := context.WithTimeout(t.Context(), 2*time.Second)
			_, err := client.ListBuckets(probe, &s3.ListBucketsInput{}, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
			cancelProbe()
			if err == nil {
				return gw
			}
			select {
			case runErr := <-done:
				stopped = true // run has returned; stop must not wait for it again
				if errors.Is(runErr, syscall.EADDRINUSE) && try < 5 {
					t.Logf("run exited early, starting it again on other ports: %v", runErr)
					continue attempt
				}
				t.Fatalf("run exited early: %v", runErr)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("gateway not ready: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestRunRejectsBadConfig(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	keys := map[string]string{"OS3Q_ROOT_ACCESS_KEY": "a", "OS3Q_ROOT_SECRET_KEY": "s"}
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"no state dir", nil, keys},
		{"no credentials", []string{"-state-dir", t.TempDir()}, nil},
		{"unknown flag", []string{"-nope"}, keys},
		{"a word that is no flag", []string{"-state-dir", t.TempDir(), "-listen", "127.0.0.1:0", "stray", "-tls-cert", "cert.pem"}, keys},
		{"admin API on an address other machines reach", []string{"-state-dir", t.TempDir(), "-admin-listen", ":7071"}, keys},
		{"profiling on an address other machines reach", []string{"-state-dir", t.TempDir(), "-pprof-listen", ":7075"}, keys},
		{"plain HTTP port beside a -listen that is plain HTTP already", []string{"-state-dir", t.TempDir(), "-listen-http", "127.0.0.1:0"}, keys},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			time.AfterFunc(5*time.Second, cancel) // a config that is taken serves until then
			if err := run(ctx, tc.args, env(tc.env), &platform.Fake{}); err == nil {
				t.Fatal("run returned nil, want an error")
			}
		})
	}
}

// -h prints the flags and is no failure. A flag that is not there gives the flags too, and its error
// is left to main, which prints what run returns.
func TestHelpAndUsage(t *testing.T) {
	for _, arg := range []string{"-h", "-nope"} {
		stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		setForTest(t, &os.Stderr, stderr)
		err = run(t.Context(), []string{arg}, os.Getenv, &platform.Fake{})
		if isHelp := arg == "-h"; (err == nil) != isHelp {
			t.Errorf("run with %s = %v", arg, err)
		}
		printed, readErr := os.ReadFile(stderr.Name())
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !strings.Contains(string(printed), "-state-dir") {
			t.Errorf("%s does not print the flags:\n%s", arg, printed)
		}
		if strings.Contains(string(printed), "nope") {
			t.Errorf("%s: run prints the error itself, and main prints it again:\n%s", arg, printed)
		}
	}
}

// site is a test installation before the gateway starts: a state directory
// with its registry, and the fake NAS.
type site struct {
	t        *testing.T
	stateDir string
	reg      *registry.Registry
	nas      *platform.Fake
}

func newSite(t *testing.T) *site {
	t.Helper()
	stateDir := t.TempDir()
	reg, err := registry.Open(filepath.Join(stateDir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &site{t: t, stateDir: stateDir, reg: reg, nas: &platform.Fake{AdminSessions: []string{adminSID}, LAN: lanAddr}}
}

// lanAddr is the fake NAS's address on its network, where the console sends S3 clients.
const lanAddr = "192.0.2.10"

// addBucket registers a bucket in a space of its own, open to the named NAS
// users, and returns the bucket's folder, which it creates.
func (s *site) addBucket(name string, users ...string) (folder string) {
	s.t.Helper()
	share := s.t.TempDir()
	if err := s.reg.AddSpace(registry.Space{Name: name + "-space", Path: share, Users: users}); err != nil {
		s.t.Fatal(err)
	}
	if err := s.reg.AddBucket(registry.Bucket{Name: name, Space: name + "-space", Dir: "folder"}); err != nil {
		s.t.Fatal(err)
	}
	folder = filepath.Join(share, "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return folder
}

// addUser adds a NAS user and gives it one access key.
func (s *site) addUser(u platform.User) registry.Key {
	s.t.Helper()
	s.nas.SetUser(u)
	key, err := s.reg.CreateKey(u.Name, "", registry.FullAccess)
	if err != nil {
		s.t.Fatal(err)
	}
	return key
}

func (s *site) start() running { return startGateway(s.t, s.stateDir, s.nas) }

// saved is the registry as the running server saved it, secrets included: the server has a registry of its own.
func (s *site) saved() registry.State {
	s.t.Helper()
	reg, err := registry.Open(filepath.Join(s.stateDir, "registry.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	return reg.State()
}

// localUser is a NAS user with this process's own ids, so no chown is needed and tests run without root.
func localUser(name string) platform.User {
	return platform.User{Name: name, UID: os.Geteuid(), GID: os.Getegid()}
}

// setForTest sets *p to v for the rest of the test.
func setForTest[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// eventually calls check until it returns nil, and fails the test with its last error if 10 s pass first.
func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after 10 s: %v", what, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// httpGet returns the status and body of a plain GET on addr.
func httpGet(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://" + addr + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// put writes a one-byte object to key with client.
func put(t *testing.T, client *s3.Client, bucket, key string) error {
	t.Helper()
	_, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader([]byte("x"))})
	return err
}

// wantCode fails the test unless err is the S3 error code.
func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != code {
		t.Fatalf("err = %v, want %s", err, code)
	}
}

// objectBody is the object's bytes, read over S3; it fails the test if they cannot be read.
func objectBody(t *testing.T, client *s3.Client, bucket, key string) []byte {
	t.Helper()
	got, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatalf("GetObject %s/%s: %v", bucket, key, err)
	}
	defer got.Body.Close()
	body, err := io.ReadAll(got.Body)
	if err != nil {
		t.Fatalf("GetObject %s/%s: read the body: %v", bucket, key, err)
	}
	return body
}

// An object written over S3 is a plain file at <share>/<bucket folder>/<key> (requirement R1).
func TestObjectIsPlainFile(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")
	client := s.start().client(rootAccess, rootSecret)
	ctx := t.Context()
	bucket, key, body := aws.String("bucket1"), aws.String("dir/hello.txt"), []byte("hello")

	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: key, Body: bytes.NewReader(body)}); err != nil {
		t.Fatal(err)
	}
	if got := objectBody(t, client, *bucket, *key); !bytes.Equal(got, body) {
		t.Fatalf("GetObject body = %q; want %q", got, body)
	}
	onDisk, err := os.ReadFile(filepath.Join(folder, "dir", "hello.txt"))
	if err != nil || !bytes.Equal(onDisk, body) {
		t.Fatalf("file on disk = %q, %v; want %q", onDisk, err, body)
	}
}
