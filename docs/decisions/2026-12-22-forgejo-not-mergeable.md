# Decision 2026-12-22-forgejo-not-mergeable

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, on CL-1085; the text of CLR-552, built there. The app's side is the CL feature *Merge problems handle themselves* (CL-1095).

## Decision

1. **Forgejo's (and Gitea's) `405 Please try again later` is not a refused merge.** After its retries it is never `merge_refused`. Every other 405 and every other refusal still is.
2. **The runner finds out which case it is**, on the publish step and in the Review upkeep alike, and logs it. It fetches the base and tries the merge:
   - it conflicts: `base_conflicts` with the files;
   - it merges cleanly: merged in, pushed, and the merge is asked for once more;
   - the branch is current: the forge's own check is slow or failed. The publish reports `merge: pending` without a reason, the Review fact `open`, so the issue stays in Review.
3. **A merge not taken is asked for again** by a later Review pass, until the forge takes it.

Defaults of the build, which Willem can veto:

- A later pass asks only once Forgejo's `mergeable` is no longer `false`: until then it would get the same 405, after a minute of retries per issue and pass. A base that moves meanwhile is merged in as always, and the merge asked for then.
- What is still to be asked for is held in memory. After a restart, a pass that sees `mergeable` `false` on an issue that may merge holds it again. One that became mergeable between the restart and the first pass is asked for only when the base next moves.
- No new reason code, so no contract change: `pending` without a reason already moves the issue to Review.

## Reason

Forgejo answers this 405 when the pull request conflicts with its base and when its mergeability check still runs or errored (`routers/api/v1/repo/pull.go` and `services/pull/check.go`, read 2026-12-22). None of these is a setting a person must change, yet CL-1085 went to Blocked for one and stayed there for four hours.
