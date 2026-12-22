# Decision 2026-12-22-own-client-state

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-516, answer A ("entries and judges, every sign-in"). Built in CLR-516. Completes points 7 and 8 of 2026-12-15-comparison-entries, which cover git only.

## Decision

1. **An entry and a judge of a comparison see no other run's sessions.** Their turns get only the issue's own folder of the client's state volume, `own/<REF>`, mounted at `/state` by `volume-subpath`, instead of the whole volume. All agents of the entry share it, one folder per client.
2. **The sign-in is mounted next to it, only when the turn runs on one.** The runner's sign-in is mounted as for any turn. The project's own is mounted the same way from the project's state volume: Claude Code's and Antigravity CLI's as one file, Codex's as a folder at `/signin`.
3. **A project's Codex sign-in moves to a folder of its own** on the same volume, `signin/codex/auth.json`, before the first such turn that runs on it, and `codex/auth.json` becomes a relative link to it. Codex renames a refreshed token into place, so its file cannot be mounted alone. Other turns follow the link. `login codex --project` follows it too, so a login that fails keeps the old sign-in; a sign-in that is a file again is moved again.
4. **The folder is made before every turn**, as tidying may have deleted it, and is deleted with the issue's sessions; a judge that kept no session loses it at the end of its run. `remove` and `uninstall` are unchanged, as there is no new volume.
5. **The session note says where the sessions are** (`own_state`). An entry or judge whose kept session is still on the shared volume starts a new one, once. An adopted entry, whose job no longer asks for isolation, goes on in its own folder, so its session resumes.

## Assumption, open to Willem's veto

- Runs of a project without a repository keep the shared volume, though they too are marked isolated for having no repo volume. They are no comparison, and moving them would lose their kept sessions.

## Known limits

- Other runs of the project still mount the whole volume, so they can read an entry's folder, as they can read any session.
- Claude Code locks its token refresh in its config folder, which entries and judges now have for themselves, so two turns that refresh the project's sign-in at the same moment do not wait for each other. This is the known race of 2026-11-30-runner-wide-credentials point 9. Codex keeps its lock next to the sign-in, which all turns share.
- Not verified: a real token refresh through these mounts.

## Reason

The app's contract says an entry cannot read another entry's work and a judge cannot tell whose work it reviews. The session files hold every edit, the model and the issue's ref. Rejected: leaving out Codex on a project's own sign-in (B), covering judges only (C), and recording the leak as a known limit (D), as each leaves a way around the contract.
