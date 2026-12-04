# Decision 2026-12-04-github-merge-right-after-push

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-355 (asked for CLR-356 on 2026-12-04) and on CLR-356 (answer A for the Review upkeep); built in CLR-356. Amends [2026-12-04-github-merge-without-protection](2026-12-04-github-merge-without-protection.md).

## Decision

1. **On the publish step's first merge request after the push, GitHub's "clean status" is treated like "Protected branch rules not configured"**: no direct merge then. The runner waits `unprotectedWait` (30 seconds), then for the checks, and merges directly, pinned to the head, once the pushed head is pending with nothing running or failed and nothing scheduled. A failed check is reported as `merge: failed` with its checks; a refusal of the direct merge is reported once as `merge_refused`, with no loop.
2. **`Forge.RequestMerge` takes `now`**: false on the first ask, true only on the runner's own ask after it saw the checks pass. GitHub merges directly on "clean status" only when `now`; otherwise it answers `ErrNoAutoMerge`. Other forges ignore it. No new method or interface.
3. **The Review upkeep asks with `now` false** after it pushed a base update, so on "clean status" it merges nothing and reports no refusal, as on "Protected branch rules not configured" (point 3 of 2026-12-04-github-merge-without-protection). Willem chose this over keeping the upkeep's direct merge.
4. Not changed: other forges, and "unstable status" on a protected repository, which stays a refusal.

## Reason

1. On a repository without branch protection "clean status" means only that nothing GitHub knows of is running or failing. Just after the push the pull request may have no check runs yet, so merging on it merges before CI starts, which point 2 of 2026-12-04-github-merge-without-protection exists to prevent.
2. The upkeep does not wait for checks, so merging there on "clean status" has the same race.
3. Cost, accepted by Willem: on a protected repository whose required checks already passed at the first request (rare, for example a head published before), the merge waits 30 seconds more.
