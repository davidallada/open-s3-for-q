# Contributing to Open S3 for Q

Thanks for contributing. This guide covers local development, quality checks, and scope rules.
Additional architecture and agent-facing notes live in [AGENTS.md](AGENTS.md).

## Scope and design rules

- **Do not patch the S3 protocol or file backend here.** Open S3 for Q embeds
  [versitygw](https://github.com/versity/versitygw). Protocol or POSIX-backend gaps go upstream to
  versitygw, or behind its `backend.Backend` interface.
- **Keep platform code isolated.** Only `internal/platform` may know it runs on a QNAP NAS.
  Everything else is tested off the NAS against the fake platform.
- **Features need a real S3 client.** Check [docs/requirements.md](docs/requirements.md) before
  proposing new S3 features; anything without a concrete client stays out of scope.
- **Console changes follow [docs/console-design.md](docs/console-design.md).** If a change adds a
  new UI component or term, document it there in the same PR.

## Local development

Install Go at the version in [go.mod](go.mod). No NAS is required for unit, race, or S3
compatibility tests.

Run the same checks CI enforces before opening a PR:

```sh
gofmt -l .                      # must print nothing
go mod tidy && git diff --exit-code -- go.mod go.sum
go mod verify
go vet ./...
go tool -modfile=tools/go.mod staticcheck ./...
go tool -modfile=tools/go.mod govulncheck ./...
go test -race ./...
```

The console's script and styles are tested in a headless Chrome. Without `google-chrome` that test is
skipped, but CI always runs it; `OS3Q_BROWSER` names another Chrome or Chromium:

```sh
go test -v -run '^TestConsoleInBrowser$' ./cmd/open-s3-for-q
```

Build the static Linux binary and run the QPKG service script test (`curl`, `openssl`, `python3`):

```sh
CGO_ENABLED=0 go build -trimpath -o qpkg/x86_64/open-s3-for-q ./cmd/open-s3-for-q
file qpkg/x86_64/open-s3-for-q | grep -q 'statically linked'
sh test/qpkg/service_test.sh qpkg/x86_64/open-s3-for-q
```

Preview the admin console off the NAS with sample data and no login:

```sh
OS3Q_DEV_LISTEN=127.0.0.1:7099 go test -v -run '^TestDevServer$' -timeout 0 ./cmd/open-s3-for-q
```

One test checks file ownership (`chown`) and requires root (CI runs it under `sudo`):

```sh
go test -c -o /tmp/cmd.test ./cmd/open-s3-for-q && sudo /tmp/cmd.test -test.v -test.run '^TestNewFilesBelongToTheUser$'
```

## Pull requests and issues

- Open an issue or discussion before large changes so scope and design align first.
- Keep PRs focused, include tests for behavior changes, and update [CHANGELOG.md](CHANGELOG.md)
  under `## [Unreleased]` for user-visible changes.
- Report security issues privately via [SECURITY.md](SECURITY.md), never in a public issue or PR.
- Participation is governed by the [Code of Conduct](CODE_OF_CONDUCT.md).
