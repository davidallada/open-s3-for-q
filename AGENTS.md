# Open S3 for Q

An S3-compatible object server that runs as a native app (QPKG) on a QNAP NAS with QuTS hero.
Objects are plain files in NAS shares, S3 identities are NAS users, and the S3 protocol layer is
[versitygw](https://github.com/versity/versitygw) embedded in our own Go binary. What it is for
users, and how to install it: [README.md](README.md).

## Build and test

Go 1.27 (the version in `go.mod`). CI (`.github/workflows/ci.yml`) runs exactly these; run them
before you push:

```sh
gofmt -l .                      # must print nothing
go mod tidy && git diff --exit-code -- go.mod go.sum
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
go test -race ./...
CGO_ENABLED=0 go build -trimpath -o qpkg/x86_64/open-s3-for-q ./cmd/open-s3-for-q && file qpkg/x86_64/open-s3-for-q | grep -q 'statically linked'   # the qpkg job, through scripts/build-qpkg.sh
```

`test/compat` builds the binary and tests it from outside with the AWS SDK, over HTTPS with a
throwaway certificate. A change to how the gateway is configured must keep it green; it is also the
gate for a versitygw version bump.

The same tests run against a server that is already up, the NAS for example:
`OS3Q_COMPAT_ENDPOINT=https://<host>:7070 OS3Q_COMPAT_CA_FILE=<cert.pem> OS3Q_COMPAT_ACCESS_KEY=… OS3Q_COMPAT_SECRET_KEY=… go test ./test/compat`.
`OS3Q_COMPAT_CA_FILE` is the server's certificate (the package makes a self-signed one; docs/architecture.md §9 says how to copy it); leave it out for a certificate the system trusts.
The key must have access to a bucket named `compat`; the tests leave their objects in it.

To measure speed, the same package times one stream of each data operation and logs MiB/s:
`OS3Q_COMPAT_THROUGHPUT_MIB=1024 go test -v -run '^TestThroughput$' ./test/compat`, locally or with
the `OS3Q_COMPAT_ENDPOINT` settings above against the NAS. It leaves about six times that size
under `throughput/` in the bucket. Where the server's CPU goes: `-pprof-listen`
(docs/architecture.md §8).

`qpkg/` is the package for the NAS. CI's `qpkg` job builds the binary into it, runs the service
script against that binary (`sh test/qpkg/service_test.sh <binary>`, which needs `curl`,
`openssl` and `python3`), and packs it with QNAP's QDK (`scripts/build-qpkg.sh`). A `.qpkg` is published only with a release:
set `QPKG_VER` in `qpkg/qpkg.cfg` and, in the same PR, regenerate the App Center feed with
`scripts/repo-xml.sh <QPKG_VER> > repository.xml` (CI fails if the two disagree). Merge, then right
away push the tag `v<QPKG_VER>`, or make a release with that tag in GitHub: App Center offers the
new version from `main` as soon as it merges, and `release.yml` attaches the package either way.
A draft release starts nothing until it is published. A tag that does not match `QPKG_VER` fails the run, and so does one at a
commit that is not on `main` or did not pass CI there.

One test needs root, because only root can give a file to another user. It skips otherwise, and CI
runs it under `sudo`:

```sh
go test -c -o /tmp/cmd.test ./cmd/open-s3-for-q && sudo /tmp/cmd.test -test.v -test.run '^TestNewFilesBelongToTheUser$'
```

Run it locally:
`OS3Q_ROOT_ACCESS_KEY=… OS3Q_ROOT_SECRET_KEY=… ./open-s3-for-q -state-dir <dir> -listen :7070 -admin-listen 127.0.0.1:7071`.
It serves the buckets in `<state-dir>/registry.json`. The admin console and API (`internal/admin`:
server-rendered pages under `/open-s3-for-q/`, and JSON under `/open-s3-for-q/api/v1/`) change that
file, but they only answer a browser that is logged in to the NAS (they ask the QTS login program
about the session cookie), so off the NAS the file is
written by hand or by tests; `test/compat/compat_test.go` shows the smallest one. Not as root, it
serves but leaves files owned by the process, and logs that.

To look at the console off the NAS, with sample data on the fake platform and no login:
`OS3Q_DEV_LISTEN=127.0.0.1:7099 go test -v -run '^TestDevServer$' -timeout 0 ./cmd/open-s3-for-q`,
then open the URL it prints; Ctrl-C stops it.

## Docs

| Doc | What it holds |
|---|---|
| [docs/requirements.md](docs/requirements.md) | What it must do, ranked, with the client that needs each item; what is out of scope |
| [docs/architecture.md](docs/architecture.md) | Components, identity and access, spaces and buckets, state, packaging |
| [docs/nas-platform.md](docs/nas-platform.md) | The QuTS hero firmware and its ZFS: versions, file cloning, the tools a contributor can use on the NAS |
| [docs/console-design.md](docs/console-design.md) | The admin console's components, container rule, vocabulary and tokens |
| [docs/backup-and-restore.md](docs/backup-and-restore.md) | For the NAS administrator: what a backup of the state holds, how to check one opens, and how to restore it on the same or a new NAS, with the checks after and how to undo it |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Local development setup, checks, and PR/release guidelines |
| [SECURITY.md](SECURITY.md) | How to report a vulnerability, and what the server trusts |
| [CHANGELOG.md](CHANGELOG.md) | What each release changed |

Add a row when you add a doc. Keep each doc on one subject.

## Rules

- We do not write or patch the S3 protocol or the file backend. A gap there goes upstream to
  versitygw, or behind its `backend.Backend` interface.
- Only `internal/platform` may know it runs on a QNAP. Everything else is tested with the fake
  platform, off the NAS.
- A requirement names the client that needs it. No client, no scope.
- Label claims about versitygw, QTS or the NAS as verified (cite the file and line, or the
  command and its output, and the date) or inferred (say what would confirm it).
- A version or API detail of versitygw or QTS is checked against the pinned source or the NAS, not
  remembered.
- Console UI follows [docs/console-design.md](docs/console-design.md). A change that needs a new
  component or a new name adds it there in the same PR.

