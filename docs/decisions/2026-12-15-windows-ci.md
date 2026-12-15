# Decision 2026-12-15-windows-ci

- **Status:** Accepted
- **Date:** 2026-12-15
- **Source:** Willem in CLR-423 ("Create tickets for adding windows-latest back"); built in CLR-436, where Willem let the agent make the `ci.yml` change.

## Decision

1. GitHub's `ci` runs the checks on `windows-latest` again, next to `macos-latest`: `go vet`, `staticcheck`, `go test -race` and `govulncheck`, without gofmt, as on macOS (a Windows checkout has CRLF line ends; Linux on Forgejo checks formatting). This replaces point 1 of 2026-11-12-ci-speedups as far as Windows goes; its other points stand.
2. A test checks a file's Unix mode (0600, 0755, ...) only off Windows, as the `secrets`, `config`, `ca` and `skillzip` tests already did: Windows has no such modes, and Go reports 0666 or 0444 there. The file must still exist on Windows.
3. Linux stays on Forgejo. The wider oldest/newest matrix in `docs/ci/platforms.yml` and Windows on ARM64 stay out.

## Reason

2026-11-12-ci-speedups turned Windows off "until there are Windows users". People now test the runner on Windows, so its checks have to run there. One Windows x86-64 job is enough: the binary is pure Go with CGO off, so the risk is per system, not per architecture.
