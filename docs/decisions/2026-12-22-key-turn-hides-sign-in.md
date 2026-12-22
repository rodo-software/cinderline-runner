# Decision 2026-12-22-key-turn-hides-sign-in

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-515, answer A. Built in CLR-515. Completes 2026-12-14-key-and-sign-in-at-once.

## Decision

1. **A container on a key cannot read the project's own sign-in.** When a Claude Code or Codex turn, or its model list, runs on a key and the project also has a sign-in of that client, an empty read-only file is mounted over the sign-in file (`/state/claude/.credentials.json`, `/state/codex/auth.json`). A Claude `setup-token` token counts as a key here. It does not matter whether the key is the project's or the runner's.
2. **The empty file is the tools volume's `complete` marker**, mounted by `volume-subpath` like the runner's Claude Code sign-in. Agents can read that volume but not write it.
3. **Only when there is a sign-in to hide.** Otherwise Docker would leave an empty file on the project's volume as the mount point, and Codex 0.179.0 refused to sign in over an empty read-only `auth.json`.
4. **The check runs with the preparation of the state volume:** once per client after a start or reload, and again after a failed turn. When the check itself fails, the turn does not run.

## Known limits

- When another turn of the same project runs on the sign-in at the same time and refreshes its token, it renames a new file over the old one. Linux then drops the mount in the other containers, so the key turn can read the new file until it ends. This follows from how Linux handles mounts and was not tested.
- A sign-in made while a run is going stays readable to that run's key turns, until a turn fails and the check runs again.
- An old Gemini CLI `oauth_creds.json` is not hidden: 2026-12-08-no-gemini-sign-in leaves it as it is.

## Reason

A project can hold a key and a sign-in at once since CLR-429, and every turn mounts the whole state volume. So an agent on a key could also read the subscription's refresh token, against the rule that only the one credential enters the container. Recording this as an exception (answer B) was rejected: a turn that does not need the refresh token should not have it, and hiding it is a small change.
