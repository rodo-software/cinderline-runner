# Decision 2026-12-04-github-merge-without-protection

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-355 (decided 2026-12-04); built in CLR-355.

## Decision

1. **The runner merges on a GitHub repository without branch protection.** This replaces "GitHub needs a protected base branch with required checks". When GitHub refuses auto-merge with "Protected branch rules not configured for this branch", the runner does not report a refusal: it waits for the checks itself and, once the pull request is pending with no check running or failed on the pushed head and nothing scheduled, asks again. GitHub then answers "clean status" and the runner merges directly, pinned to the head (CLR-353). A failed check is reported as `merge: failed` with its checks; a refusal of the direct merge is reported once as `merge_refused`, not tried again.
2. **Before its first look at the checks the runner waits a short fixed time after the push**: 30 seconds, one constant (`unprotectedWait` in `internal/run/publish.go`). The number is the planner's proposal, not Willem's. The wait applies only on this path: a repository with protection waits for nothing extra.
3. The Review upkeep, which asks for a merge after it updated a branch and does not wait, merges nothing on this answer and reports no refusal.

## Reason

1. The step said `merge: true` and the owner set no rule that forbids it. Before, merges on such a repository worked only when GitHub happened to answer "clean status", which is timing.
2. Without required checks nobody can know a check is still to come, and just after the push the pull request has no check runs yet, so the runner would merge before CI starts.
