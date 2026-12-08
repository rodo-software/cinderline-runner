# Decision 2026-12-08-antigravity-cli

- **Status:** Accepted
- **Date:** 2026-12-08
- **Source:** Willem on CLR-396, answer A (a sign-in only, no key). Follows 2026-12-08-no-gemini-sign-in point 4. The rest is how Antigravity CLI 1.5.26 works, checked as said below. Adds to 2026-11-30-runner-wide-credentials (points 8 and 9: a third client with a runner's sign-in).

## Context

Google names Antigravity CLI (`agy`) as Gemini CLI's replacement for a Google subscription (Code Assist for individuals, Google AI Pro, Google AI Ultra). It is a closed-source Go binary, one per platform, which Google's `install.sh` downloads from its bucket after reading a release manifest. Google's FAQ (updated 2026-12-01) allows running the unmodified `agy -p` headless, also from another harness. It forbids using its OAuth tokens outside agy and sharing one subscription between users. The runner downloads it on the user's machine from Google, as it does Claude Code, and only ever mounts its token file for agy itself.

It can also run on a Gemini API key (`"modelProvider": "gemini"` plus `GEMINI_API_KEY`), which is what Gemini CLI on a key already does.

## Decision

1. **A sign-in only (answer A).** Client `agy` runs on its own Google sign-in, the project's (`login agy --project KEY`) or the runner's (`login agy`), never on a key. `key set agy` is refused as an unknown key. A turn's credential is the project's sign-in, else the runner's; detection reports `missing_credential` without either. `client.RunnerLogins` is Claude Code, Codex and Antigravity CLI.
2. **The binary.** In the tools volume as `bin/agy`, for glibc and musl images alike: Google ships a build for each, the musl one static. It follows Google's releases like the other clients. The runner reads the four manifests (`manifests/linux_{amd64,arm64}[_musl].json`), takes the release only when all four name the same version and build and each URL is the one the runner makes of them, and checks each tarball against its manifest's SHA-512. pins.go pins 1.5.26 with its build number and the four hashes. `pin agy VERSION` is refused, as the manifests name only the latest release: a release that fails the runner's check is not taken anyway. Every agent container gets `AGY_CLI_DISABLE_AUTO_UPDATE=true`.
3. **Its home.** Antigravity CLI keeps everything in `$HOME/.gemini` and follows no variable to put it elsewhere (`GEMINI_HOME` and `GEMINI_DIR` did nothing). So each turn's shell links `$HOME/.gemini` to `/state/agy/.gemini` on the project's state volume. A `HOME` on the state volume would also take the agent's own caches there and hide what the image keeps in its home. An image without a writable home for uid 1000 (`HOME=/`) gets a fresh one in `/tmp` for the turn. The login and the model list go through the same link.
4. **The sign-in.** `login agy` runs `agy acp --login`: it prints Google's sign-in link, takes the code pasted back, saves the token and exits, without a model turn. Without D-Bus, as in a container, Antigravity CLI keeps the token in a file, `.gemini/antigravity-cli/antigravity-oauth-token`, not in a keyring. A turn on the runner's sign-in gets that file mounted from `cinderline-signin-agy` over the project's state volume, as Claude Code's (`volume-subpath`): Antigravity CLI writes a refreshed token into the file in place, never by a rename.
5. **A turn.** `agy --input-format stream-json --output-format stream-json --dangerously-skip-permissions`, plus `--conversation ID` to resume, `--model` and `--effort` when set. The prompt goes in on stdin as one `{"event":"user",…}` message: `-p` takes the prompt only as an argument, which Linux cuts at 128 KiB. Closing stdin ends the process after that turn. It has no turn limit, so `MaxTurns` is not passed.
   - **Parsed:** the session is `conversation_id`; the report is the text deltas of its `agent_response` steps after its last tool step; the tool calls are its `tool` steps, timed from their `ACTIVE` to their `DONE` or `ERROR` line, a daemon (`IsDaemon`) until the turn's end. The usage is the `result` event's, the conversation's total so far, as Codex's (decision 2026-11-24-codex-usage-difference): input without the cached part, output with thinking. An error result counts no tokens and gives none, so the total before it stays.
   - **No usage limit yet:** a quota error is an ordinary failure, as for Gemini CLI. Its form on a subscription was not seen.
6. **MCP.** Antigravity CLI expands no variable in its MCP config (`$VAR`, `${VAR}` and `${env:VAR}` reached the server as typed), so the config must hold the scoped token. The turn writes it, mode 0600, to `/tmp/cinderline-agy-mcp.json` in its own container, which goes with the container. The state volume holds only a link to that path from `.gemini/config/mcp_config.json`. The path is the same in every container, so parallel turns of a project never read each other's. A worker's config has no server.
7. **Skills.** Antigravity CLI loads global skills one level deep from `.gemini/skills/<skill>/SKILL.md`, so each skill folder of the run's packages and library is mounted there read-only, over a tmpfs, as Gemini CLI's plain skills (`skillFolderMounts`). A package's plugin manifest and hooks are not loaded. It always loads the repository's `AGENTS.md` and `GEMINI.md`, also for workers: no switch was found (as Gemini CLI).
8. **Hosts.** `daily-cloudcode-pa.googleapis.com:443` (the model calls and the account's eligibility check) and `oauth2.googleapis.com:443` (the token refresh). Two more hosts are not allowed, by 2026-11-25-client-own-traffic, as a turn went on with each refused. `play.googleapis.com` gets its telemetry, which no flag, variable or setting of 1.5.26 turns off (its settings say the choice is kept with the account). `www.googleapis.com` gets `GET /oauth2/v2/userinfo`. Each turn that tries them shows them as refused hosts.
9. **Models.** `agy models` with the turn's credential, one slug per line, in the order it prints them. The slugs carry the effort (`gemini-4-neon-high`); `--effort` is passed when the agent has one.

## Verified

With the real 1.5.26 binaries (linux-arm64 glibc run; linux-x64 and linux-arm64-musl downloaded), each matched against its manifest's SHA-512. They ran behind a logging TLS-intercepting proxy that answered Google's OAuth token endpoint with fake tokens, served a fake Gemini API for the turns on a dummy API key, and refused every other host.

- The sign-in path: `acp --login` with a pasted code saved `antigravity-oauth-token`, and file storage was used as no D-Bus session bus was found. An expired token was refreshed and written in place: the same inode, through a linked `$HOME/.gemini` too.
- Unsigned, a turn with stdin from a pipe fails at once with "authentication required".
- A turn's output shape, its tool steps, a failed tool call, resuming by `--conversation`, a 429 error, and that the usage is the conversation's total. The testdata is that output.
- The prompt reached the model from stdin. The MCP server got the token from the linked config. A skill in `.gemini/skills/<skill>` reached the model, one nested deeper did not. `HOME=/` fell back to a temp home and the turn succeeded. These were checked by running the runner's own `agyShell` and `agyArgs`, with `/state` pointed at a temp folder.
- The hosts named in point 8, per path: the sign-in reached only `oauth2.googleapis.com`; a signed-in turn reached `oauth2.googleapis.com`, `www.googleapis.com`, `daily-cloudcode-pa.googleapis.com` and `play.googleapis.com`.

## Not verified until Willem runs the smoke check

`AGY_SIGNED_IN=1 scripts/smoke-clients.sh agy`, after `cinderline login agy`, on Willem's machine (decision 2026-11-26-client-smoke-check). No Docker, no real Google account and no subscription were available here.

- A real model turn on a subscription, and every host it needs: the fake proxy refused `daily-cloudcode-pa.googleapis.com`'s eligibility check, so nothing after it was seen. The smoke check's `hosts` line lists any host refused.
- A turn in a real agent container as uid 1000, the runner's sign-in file mount (`volume-subpath` of a file, as Claude Code's) and two projects refreshing at once. Antigravity CLI takes no lock that two projects would share.
- What a subscription's quota error prints, so that it can become `usage_limit`.

## Reason

Willem chose A, a sign-in only, over reusing Gemini CLI's key (B) or a key of its own (C). The point of the client is a Google subscription, and Gemini CLI already runs on a Gemini API key. The rest follows what Antigravity CLI 1.5.26 does, checked as above, in the shapes the other clients already use.
