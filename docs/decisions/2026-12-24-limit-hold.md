# Decision 2026-12-24-limit-hold

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem's answers on the app's CL-1155 (1A: every ticket on the subscription waits; 3A: without a reset time the ticket is blocked), and CLR-591, the runner's side of CL-1177 (app decision 2026-12-24-limit-hold-in-pending). Point 8: CLR-593, the runner's side of CL-1179.
- **Extends:** [2026-12-05-claude-usage-limits](2026-12-05-claude-usage-limits.md), whose percentage limits work as before.
- **Extended by:** [2026-12-24-codex-limit-hold](2026-12-24-codex-limit-hold.md), the same for Codex.

## Decision

1. **What it is.** After a Claude turn hit its subscription's 5-hour or weekly limit, the runner starts no new run on that sign-in until the limit resets: a **limit hold**. It needs no `claude_five_hour_limit` or `claude_week_limit`.
2. **What sets it.** A `run` step's turn on a sign-in that ends as `usage_limit` with `limit` `session` or `week` (decision 2026-12-07-claude-limit-kind) and a reset still to come. A model's weekly limit holds that model only (point 8). Credits, a limit of no known kind, one without a reset time and an API key set none, and neither does a turn served on overage (decision 2026-12-07-claude-overage).
3. **Where it is kept.** With the sign-in's windows in `claude-windows.json`, one per window, so it survives a restart and holds in every project on that sign-in and in no other.
4. **What is sent.** The `usage_limit` outcome has `held: true` only when the hold is written, which happens before the outcome is sent. The report has the client and its sign-in access as `usage_held`, with the window at utilization 100 of limit 100 and its reset. When a percentage limit holds the same sign-in too, the one that resets last is reported.
5. **What ends it.** Its reset; a change of that sign-in's credential (`login`, `key set`, `key delete`), as for the windows; or a turn on that sign-in that started after the hold was set and finished. A turn that started before says nothing about it, and neither does one that did not finish.
6. **What goes on.** Runs already going and their next steps, and any job the app offers while the client is held: the runner refuses none, which is how the app's "Try now" works.
7. **Shown** in Settings → Runs and by `cinderline claude-limits`, with the time it ends.
8. **One model's weekly limit** (`limit` `model_week`) holds only the model the turn was asked to run on, on that sign-in; its other models run (CLR-593).
   - **Kept** in the same file, by model, so several can be held at once, each until its own reset.
   - **Sent** as `held_models` on the client's sign-in access, and on the client itself when the runner's own order uses that sign-in. The state stays `ready`, or `usage_held` when a window holds the sign-in too. The outcome has `held: true` as in point 4. An API key has none.
   - **Ends** as in point 5, but of the finished turns only by one on the same model and sign-in.
   - **A shared limit is not guessed:** a model that shares the limit with another is held only after it hit the limit itself.

## Reason

The app can only put a ticket that hit the limit in Pending, instead of Blocked, when nothing starts it again before the reset. Only the runner knows which sign-in a turn used and which projects share it. A finished turn ends the hold because it shows that the subscription serves turns again.

## Assumptions, open to Willem's veto

- "Finished" is the outcome `finished` only: a turn that ended at its turn or time limit, idle or stopped, leaves the hold. A resolve step's turn that finishes ends it too.
- A turn that finishes on overage ends the hold. Without a percentage limit new runs go on on overage anyway (decision 2026-12-07-claude-overage, point 3).
- A turn still going on the old credential when it changes sets no hold on the new one and does not bring the old windows back: the file keeps when the credential changed. If that turn hits the limit, its ticket is blocked as before, as nothing is held.
- A turn whose step names no model, so it runs on the client's default, sets no model hold: there is no model to name in the report. Its ticket is blocked as before.
- A finished turn on any model ends the 5-hour and weekly holds, as before point 8.
