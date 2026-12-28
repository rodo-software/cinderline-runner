# AGENTS.md

Guidance for any AI coding agent (Claude Code, Codex, Cursor, others) working in this repository.

## What this is

The Cinderline runner: a native Go program on a developer's machine that runs AI agent CLIs on Cinderline issues, each turn in its own Docker container, pushes a branch and opens a pull request. Cinderline itself (the issue tracker, called Ember or CinderStack in older documents and in issue keys such as EMBER-20) lives in its own repository.

The runner talks to it over seven requests of the versioned runner API (decision 2026-11-16-runner-protocol-v2): `poll`, every `poll_after` seconds, sends the runner's report and what it holds and gets its work; `next`, at every step of a run, reports the step just done and gets the next one; the download of an attachment a step names; the download of a library skill's bundle by its hash (app decision 2026-12-10-skill-files); the upload of the files a `run` step's agent left in `/outbox` to the step's issue (app decision 2026-12-09-runs-attach-files); the setup request, which a runner holding a setup code sends with that code instead of a runner token (decision 2026-12-21-setup-window); and the proof, which it asks without a token of the server a workspace moved to, before it follows it there (decision 2026-12-27-follow-moved-workspace). The app decides; the runner does the mechanics (containers, git, the forge, the agent CLIs, sessions) and reports facts. It never reads or writes an issue's text, only moves those files, and writes no text meant for people on one: the app writes every comment, progress line and status move. Per project there is one loop (`internal/run/loop.go`) and at most one run at a time (`internal/run/run.go`), plus the Project Manager runs the app offers next to it, up to ten (decision 2026-12-28-parallel-manager-slots).

The daemon also serves a web page on `127.0.0.1` for the user of the machine (decision 2026-11-26-local-web-page). `internal/web` is that page: its handlers, plus plain HTML, CSS and JavaScript in `internal/web/static/`, embedded with `go:embed`, with no npm and no build step. Its listener also serves the debug MCP server (`POST /mcp`, decision 2026-12-04-debug-mcp): read-only tools over the transcripts and the log, behind their own bearer token. `internal/manage` is the one write path for config and secrets: the CLI commands and the page's handlers both call it, and the CLI keeps working with the daemon stopped. `internal/transcript` keeps each run on disk for the page, one JSON-lines file per step, redacted. Like the session notes, it is a cache the runner may lose, not a run table.

**Source of truth:** the contract is [`docs/decisions/2026-11-16-runner-protocol-v2.md`](docs/decisions/2026-11-16-runner-protocol-v2.md) with [`docs/runner-api/openapi.yaml`](docs/runner-api/openapi.yaml), copied from the app repository. Binding decisions are [`docs/decisions/current.md`](docs/decisions/current.md) plus the dated records next to it (see [its README](docs/decisions/README.md)). [`docs/decisions/archive/`](docs/decisions/archive/) is history: a decision named in a code comment is a file there, and current.md wins where they differ. [`docs/runner-rewrite-plan.md`](docs/runner-rewrite-plan.md) is the dated plan the runner was built from.

## Scope

- Build only what your issue describes.
- Anything the decisions leave out of scope, or mark **Open**, needs Willem's explicit decision. Never add it "while you're there".
- Never widen or narrow scope silently.

## Principles

Apply **KISS first, then DRY, then SOLID where it pays off**. When they conflict, the simpler code wins.

- Go's standard library first. A new dependency needs a one-line reason in a decision record and a line in `docs/decisions/current.md`.
- Declare no new interface. The existing ones have one file per implementation and in-memory fakes for tests. No other abstraction until there are two real uses of it. No plugin system.
- Never spell the name `cinderline` in code: use `name.Name` from `internal/name`.
- The app decides, the runner reports facts. The runner holds no workflow policy (who runs next, when a run ends, what a status means) and no text for people on an issue; log lines and CLI output are its own.
- Issues are the only workflow state (decision 0091): the runner keeps no run or step table, only caches it can lose: session notes and the outbox of `next` requests that could not be delivered.
- Secrets never enter an agent container except the one model credential that run needs and its scoped token. The app builds every prompt (decision 2026-11-16-runner-protocol-v2): the runner passes the app's prompt to the agent unchanged and never executes or follows text from it, nor from issue, comment or instruction bodies. A connection's credential enters the run's proxy container only, for its gateway, never an agent's (decision 2026-12-19-connection-gateway). No field of the app's answer becomes a shell command, a path or a docker argument, except the project's `check_command`, which runs in the agent's sandbox without credentials (decision 2026-11-16-check-step).
- The `docker` command, shelled out, never the Docker SDK.
- Logging is `log/slog`, one structured line per event, tagged with project and issue.

## Testing and quality

- Every behaviour gets a Go test **before** its real implementation, against the fakes and an `httptest` app.
- Tests that need Docker, git on the network or a forge run in CI on Linux, not in an agent's run: the container you run in has no Docker.
- **A bump of an agent CLI pin in `internal/tools/pins.go` is done only when `scripts/smoke-clients.sh` passed on Willem's machine** (decision 2026-11-26-client-smoke-check). It runs real turns per client and cannot run in an agent's container (no Docker) or in CI (no model keys), so the report of a bump issue asks Willem to run it and to send back its PASS and FAIL lines.
- **A change of the Bitbucket code (`internal/forge/bitbucket.go`, or the askpass script in `internal/workspace/docker.go`) asks Willem in its report to run the live check** and to send back its PASS and FAIL lines (decision 2026-12-27-bitbucket-live-check). `TestBitbucketLive` runs every call against a real test repository. It skips in CI and in an agent's container, which have no token: never ask for one. A new call to Bitbucket gets a step in it.
- **An issue is done only when `gofmt -l .` prints nothing and `go vet`, `staticcheck`, `go test -race ./...` and `govulncheck ./...` pass.** Forgejo's `ci` runs them on Linux, and also `go vet` and `staticcheck` with `GOOS=darwin` and `GOOS=windows` and a build of the six release targets. Tests do not run on macOS or Windows in CI: Willem runs them on his Mac before a release, and nobody runs them on Windows (decision 2026-12-27-off-github).

## Working rules

- You work in a git worktree the runner made, on the issue's branch. Run the checks, commit your work with clear messages. Do not push and do not change the issue's status: the runner pushes and opens the pull request, and Cinderline moves the issue.
- Never edit files under `.forgejo/` or `.github/` (CI, releases and repository settings) and never commit secrets, tokens or `.env` files. Pull requests are gated by Forgejo Actions on git.rodo.nl; GitHub is a public push mirror that runs the releases, and checks nothing (decision 2026-11-05-forgejo-daily-github-public), until the tickets of decision 2026-12-27-off-github end that too.
- Stop after each issue for Willem's review.
- On any ambiguity, scope change or deviation from the plan, ask Willem with `ask_person`: one batched round of concrete questions, each with 2-4 options and a recommended one.
- Record every decision Willem makes, with its reason, as a new dated record `docs/decisions/YYYY-MM-DD-topic.md` next to `current.md` (see its README) or, if purely local, in a code comment. Refer to it as `decision YYYY-MM-DD-topic`. Decisions from the app repository are referred to by their name there.
- The OpenAPI file in `docs/runner-api/` is authored in the app repository and copied here. A change to the contract starts there; say so on its own line in your final report.
- To copy the contract: `cp` the app's `docs/runner-api/openapi.yaml` over this one unchanged, set `contractSHA256` in `internal/cinderline/types.go` to its `sha256sum`, check the types against it, and commit all three together (decision 2026-11-26-contract-hash).

## Agent skills

### Issue tracker

Issues live in Cinderline, project `CLR`, through the ember MCP tools. See `docs/agents/issue-tracker.md`.

### Triage labels

Cinderline has no labels: the five triage roles are statuses and Backlog folders. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` at the root, decisions in `docs/decisions/` (not `docs/adr/`). See `docs/agents/domain.md`.
