# Decision 2026-12-24-codex-limit-hold

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem's answer 2A on the app's CL-1155 (Claude and Codex both), and CLR-592 (app decision 2026-12-24-limit-hold-in-pending).
- **Extends:** [2026-12-24-limit-hold](2026-12-24-limit-hold.md) to Codex, and [2026-12-08-codex-usage-limits](2026-12-08-codex-usage-limits.md) with a second moment at which the windows are read.
- **Changes:** [2026-12-07-claude-limit-kind](2026-12-07-claude-limit-kind.md), which says that Codex sends no `limit`.

## Decision

1. **How it is recognised.** After a `run` step's Codex turn on a ChatGPT sign-in that would be reported as `failed`, the runner reads that sign-in's 5-hour and weekly windows again, from `account/rateLimits/read`. A window at 100% with a reset still to come means the turn stopped at the limit. The text of Codex's error is not read.
2. **What is sent.** `usage_limit` with `limit` `session` (5-hour) or `week`, `resets_at` and `held: true`, with the turn's own error and output tail. When both windows are full, the one that resets last counts.
3. **What is held.** The limit hold of 2026-12-24-limit-hold, kept in `codex-windows.json`, with the same ends, and shown in Settings → Runs and by `cinderline codex-limits`.
4. **When nothing changes.** No full window, no answer, a read that fails or takes over a minute: the turn stays `failed` with its own error. An API key is never asked. Neither is a turn that was signed out, stopped, idle, at its time limit or out of memory, nor a `resolve` step, which does not take `usage_limit`.
5. **What it costs.** One start of the container that also lists Codex's models, per failed Codex turn on a sign-in. It runs no turn and uses no usage. The report of the failed turn waits for it, at most a minute.
6. **What was read is kept** as last seen, as after the 10-minute read, and logged with its percentages.

## Reason

Willem wants a Codex ticket at its limit to wait in Pending as a Claude one does. The windows and their resets are Codex's documented API, while the wording of an error can change with any release. The read of up to 10 minutes ago can be from before the limit was reached, so it is made again.

## Assumptions, open to Willem's veto

- A turn that failed for another reason while a window is full is reported as `usage_limit` too: the retry would stop at the limit anyway.
- When the sign-in changed during the turn, or the hold could not be written, the turn stays `failed`, so the app's retry runs, on the new sign-in. `usage_limit` without `held` would block the ticket.
- Codex may report a little less than 100% at the limit. Then the turn stays `failed`; the log has the percentages, to be checked once on a real runner.
