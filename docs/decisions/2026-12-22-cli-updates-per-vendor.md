# Decision 2026-12-22-cli-updates-per-vendor

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CL-1079, question 3, option B, for the feature *CLI updates: one vendor's failure stops nothing else, and shows in the app*. Built in CLR-549. It amends points 1 and 3 of 2026-11-27-agent-cli-updates. The ticket that reports a failed update to the app adds to this record.

## Decision

1. **Each CLI's release is resolved on its own.** A CLI whose release cannot be read, because a request fails or its answer is refused, keeps its live version and hashes for this update, as one that failed its check does. The others go on: the check, Claude Code's jump ahead of `stable`, a pin.
2. **One warning per CLI** that could not be read, with its name, its live version and the error. It is tried again at the next update.
3. **A pinned CLI** whose pinned release cannot be read keeps its live version, with the same warning. A pin the config may not hold (an unknown client, not a version, a pin of `agy`) still stops the whole update.
4. **A CLI without a live version** stays without one until its release can be read.
5. **Claude Code** whose `stable` cannot be read keeps its live version whole: it does not go ahead to `latest`, and a runner that is ahead stays ahead with its mark, as an unread `stable` has not caught up.
6. **Antigravity CLI** still needs all four of Google's manifests to name the same release. Updating it only on the platforms Google still publishes was option C, left out.

Points 2 to 5 are the defaults of the issue and its build, which Willem can veto.

## Reason

On 22 December 2026 Google published Antigravity CLI 1.6.2 without its two musl manifests. The update stopped at the first answer that failed, so no runner took a new release of any CLI, and neither a pin nor the jump to a Claude Code with new models worked. Two days before, one reset connection to npm did the same for an hour.
