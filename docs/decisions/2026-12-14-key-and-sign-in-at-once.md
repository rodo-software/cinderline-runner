# Decision 2026-12-14-key-and-sign-in-at-once

- **Status:** Accepted
- **Date:** 2026-12-14
- **Source:** Willem, CLR-429 (the runner's half of app CL-768, decision 2026-12-13-team-line-and-lineups in the app repository). His example: "Claude Opus over subscription, then Claude Opus over API when the subscription reached a limit."

## Decision

1. **A client holds a key and a sign-in at the same level at once.** `cinderline login` no longer deletes that client's stored key of the same level, and `cinderline key set` leaves the sign-in. Each says what the client now has once it has both. `key delete` and signing in again work as before. This changes 2026-11-30-runner-wide-credentials (and 2026-11-19-login-replaces-key) where a login deletes the key.
2. **A Claude `setup-token` token is a sign-in**, not a key. It still shares the one Anthropic credential slot with an API key, so storing one replaces the other; a key beside a subscription is a `cinderline login claude` beside an API key.
3. **The accesses.** Claude Code and Codex, which have both kinds, have a sign-in access and a key access. A step whose entry names `signin` or `key` runs on that access: the project's own of that kind first, else the runner's. For Claude, a project's `setup-token` token comes before the project's login. A step that names an access the runner does not have is `not_started`, never run on the other access, which bills another account. Gemini CLI, Mistral Vibe, OpenCode and Antigravity CLI have one kind and report and run as before.
4. **A step that names no access keeps the runner's own order:** the project's key, the project's sign-in, the runner's key, the runner's sign-in. A project or runner with one credential per client keeps exactly what it had; nothing is migrated.
5. **The report.** Each Claude Code and Codex client reports `accesses`: each access it has with its state, `ready`, `invalid_credential`, or for the sign-in `usage_held` with its window. A key is checked as the client's own key is; a sign-in is never checked, so it is `ready`. The client's own `state` and `held` stay the client's in the runner's own order, for an app that reads no accesses, as the contract says.
6. **The subscription limits hold back the sign-in only.** A client whose credential by the order is a key is not `usage_held`. Claude's windows are seen on its sign-in's turns; Codex's are read from the sign-in every 10 minutes, also when its credential by the order is the key.
7. **A usage entry names the access that ran** when its step named one; `signed_out` names the credential that access used, as before.
8. **Shown.** `cinderline key list` lists a Claude `setup-token` token as a sign-in and each client's sign-in beside the keys; `cinderline status` lists each client's sign-in and key with its state under its project; the page's texts no longer say a login replaces the key, and it shows a `setup-token` token as a sign-in.

## Reason

A lineup can run the same model on a subscription and fall back to an API key when the subscription is at its limit. For that the runner must keep both, say which it has and run the one a step names. The order for a step without an access stays, so an app that names no access, and every existing setup, works as before.
