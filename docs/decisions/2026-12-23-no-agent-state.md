# Decision 2026-12-23-no-agent-state

- **Status:** Accepted
- **Date:** 2026-12-23
- **Source:** CLR-575 (audit CLR-556, finding 18), whose proposed fix Willem put in To do. Built in CLR-575. Changes point 1 of 2026-11-24-model-lists ("with the client's state volume"); the rest of that record stands.

## Decision

1. **Outside a turn, no agent CLI starts on state an agent can write.** The containers that list a client's models and that sign a client in get an empty state folder: a tmpfs at `/state` and at each of the client's `stateDirs`, gone with the container. Not a folder of the state volume, as a comparison's entry has: ordinary turns mount that volume whole.
2. **A model list gets only the sign-in it runs on**, writable, as the CLI may refresh it: the mounts of 2026-12-22-own-client-state. So a project's Codex sign-in moves to `signin/` at the first model list that runs on it. On a key it gets no sign-in at all, so it no longer needs the empty file over one of 2026-12-22-key-turn-hides-sign-in; a turn still does.
3. **A model list is hardened as a turn is**: `--cap-drop ALL`, `no-new-privileges` and the project's memory limit, and Claude Code gets `--strict-mcp-config`. It stays on Docker's default network.
4. **`login` saves its sign-in itself.** The volume is mounted at `/signin`, not as the CLI's state, and once the CLI succeeded a shell writes the one sign-in file there, in place. A login that fails or saves nothing keeps the old sign-in and is an error.

## Reason

Checked in CLR-575, with planted files, a fake credential or none, and only a listener on the same machine:

- Claude Code 2.1.354's listing ran a planted `SessionStart` hook and `apiKeyHelper`, with `--strict-mcp-config` too; that flag stops a planted MCP server only.
- Antigravity CLI 1.6.1's `agy models` ran a planted MCP server, without a sign-in.
- Codex 0.180.0's and Gemini CLI's listings ran none of the planted commands.
- `claude auth login` ran a `BROWSER` from a planted `settings.json` and sent the token exchange to the proxy it named; `codex login` did the latter from a planted `.env`. The runner's own sign-in was not affected, as no turn mounts that volume's config.

The other containers outside a turn are safe: detection's version and key checks mount no state volume, and those that prepare, check or tidy one run only a shell, `test` or `find` in the git image, without a network.

## Assumption, open to Willem's veto

- `login` is fixed here too, as the issue asks to look at it for the same problem and it had it.

## Known limits

- Claude Code locks its token refresh in its config folder, so a model list and a turn that refresh a sign-in at the same moment do not wait for each other: the known race of 2026-11-30-runner-wide-credentials point 9, now for a project's own sign-in too.
- After `login claude --project` to another account, the project's `.claude.json` still names the old one, as it already does when the runner's sign-in changes.
- Putting the model list behind the egress proxy is stronger and was left out as a larger change.
- Not verified: real lists and sign-ins on Docker. Willem checks each client's list on a key and on a sign-in, and a `login`.
