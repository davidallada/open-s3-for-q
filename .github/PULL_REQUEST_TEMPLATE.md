## What and why

<!-- What changes, and the reason. Link the issue if there is one. -->

## Verification

<!-- What you actually ran, not what should pass. -->

- [ ] `gofmt -l .` / `go mod tidy` / `go vet ./...`
- [ ] `staticcheck` / `govulncheck`
- [ ] `go test -race ./...`
- [ ] `sh test/qpkg/service_test.sh <binary>` (if touching packaging or service scripts)

## Notes for the reviewer

<!-- Anything non-obvious: a rejected alternative, a follow-up left out on purpose, or a
     behavior change users will notice. -->
