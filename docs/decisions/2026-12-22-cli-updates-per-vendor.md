# Decision 2026-12-22-cli-updates-per-vendor

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CL-1079, question 3, option B, for the feature *CLI updates: one vendor's failure stops nothing else, and shows in the app*, built in CLR-549; and questions 4 and 5, option B each, for the report (points 7 to 11), built in CLR-550. It amends points 1 and 3 of 2026-11-27-agent-cli-updates. The app's side is its decision 2026-12-22-cli-update-errors.

## Decision

1. **Each CLI's release is resolved on its own.** A CLI whose release cannot be read, because a request fails or its answer is refused, keeps its live version and hashes for this update, as one that failed its check does. The others go on: the check, Claude Code's jump ahead of `stable`, a pin.
2. **One warning per CLI** that could not be read, with its name, its live version and the error. It is tried again at the next update.
3. **A pinned CLI** whose pinned release cannot be read keeps its live version, with the same warning. A pin the config may not hold (an unknown client, not a version, a pin of `agy`) still stops the whole update.
4. **A CLI without a live version** stays without one until its release can be read.
5. **Claude Code** whose `stable` cannot be read keeps its live version whole: it does not go ahead to `latest`, and a runner that is ahead stays ahead with its mark, as an unread `stable` has not caught up.
6. **Antigravity CLI** still needs all four of Google's manifests to name the same release. Updating it only on the platforms Google still publishes was option C, left out.

7. **What a failed update is.** A CLI's update failed when its release could not be read, or when a release other than the live one was read and did not go live: it failed the check, or the check could not run or be saved. A `latest` of Claude Code that could not be read, listed or checked counts for Claude Code, also while `stable` is fine. Not failed: a `latest` no project could ask, as none runs with a signed-in Claude Code that listed models; a `latest` without a new model; a Claude Code held ahead of `stable`. An update that a reload cuts short, or that a bad pin stops, counts for nothing.
8. **Reported from two in a row** (question 5), so a vendor's one-off hiccup shows nothing. Each project's poll then has one error of kind `cli_update` for the CLI, with one of the codes `cli_release_unread`, `cli_release_failed_check` and `cli_release_unchecked`, until the first update of that CLI that works. The count is in memory: a reload keeps it, a restart of the runner starts at none.
9. **Only for a CLI that is ready in that project** (question 4) at its last detection; `usage_held` counts as ready.
10. **The same failure has the same words** from update to update, so the app does not reload its pages for it: the IP addresses and ports of a network error are left out. The log keeps the whole error.
11. **Release order: the app first.** An app that does not know the kind answers the whole poll with `422`, so a runner release with this goes out only once CL-1080 is live.

Points 2 to 5, 7 and 10, and the count in memory, are the defaults of the issues and their build, which Willem can veto.

## Reason

On 22 December 2026 Google published Antigravity CLI 1.6.2 without its two musl manifests. The update stopped at the first answer that failed, so no runner took a new release of any CLI, and neither a pin nor the jump to a Claude Code with new models worked. Two days before, one reset connection to npm did the same for an hour. The failure was a warning in the runner's log only, so a customer kept old models for a day and nobody could see why without their terminal.
