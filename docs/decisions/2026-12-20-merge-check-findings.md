# Decision 2026-12-20-merge-check-findings

- **Status:** Accepted
- **Date:** 2026-12-20
- **Source:** Willem, 2026-12-20, CL-899 (app decision 2026-12-20-merge-check-notes, point 5); the contract in CL-904; built in CLR-483, with Willem's answer B there on GitHub's extra request.
- **Changes:** the runner's side of app decision 2026-12-10-check-merge-status, where a merge check sent only the pull request's state.

## Decision

1. **The forge is the only source** (Willem, 2026-12-20, CL-899: "The Forge stays the boss, if it doesn't supply info, we can't report it"). A merge check reads what `MergeState` reads and nothing else: no trial merge, no clone, no fetch, no base merged, no push, no pull request opened, no merge asked for, no log read. Where the forge says nothing, the runner sends nothing.
2. **An open or failed pull request's fact also carries:**
   - `running`: a check of its head has not finished, as `MergeState` reads it.
   - `checks`, with `failed` only: the failed checks by name, no description, URL or log; the client sends the first 20 with a name, each clipped and without URLs.
   - one reason, the most telling first: `merge_check_conflicts`, `merge_check_unmergeable`, `merge_check_status` (`status`, the forge's own word), `merge_check_not_scheduled` (the forge has no merge scheduled, `PullState.Unscheduled`). Sent as a review fact's reason: redacted, URLs removed, clipped.
   - Merged, closed and none send none of it; unknown keeps its own reason (2026-12-20-merge-check-unknown).
3. **What each forge's merge answer is**, checked against its API documentation on 2026-12-20 and recorded answers in the tests:
   - **Forgejo:** `mergeable` on the pull request the list already returns. `false` is also a draft or a merge still being tested, so it is `merge_check_unmergeable`, never a conflict; absent says nothing.
   - **GitHub:** `mergeable_state` and `mergeable` of the single pull request (`GET /pulls/{n}`); the list leaves them out. `dirty`, or `mergeable` `false` (GitHub's word for conflicts), is a conflict; `clean`, `has_hooks`, `unknown` and an empty state say nothing; any other (`blocked`, `behind`, `unstable`, `draft`) is `merge_check_status`.
   - **GitLab:** `detailed_merge_status` of the single merge request, already read, for every open one, a scheduled merge or not: `conflict` is a conflict, `mergeable` says nothing, any other is `merge_check_status`.
   - **Bitbucket:** gives no merge answer; it sends no reason, only `running` and `checks`.
4. **Only a merge check pays GitHub's extra request** (Willem's B in CLR-483): `Forge.MergeState` takes `merge`, true only from a merge check; GitHub alone reads the single pull request then. The Review upkeep, publish's merge wait and tidying send the requests they sent before, and their facts and reasons are unchanged: they do not read the new `PullState` fields.
5. **Needs an app that has CL-904:** an older app refuses a poll with the new fields (`422`).

## Reason

Willem decided the note says what the check found, and that the forge is its only source, so a check stays a read that answers within the minute. The extra GitHub request is a merge check's alone because the upkeep reads every open Review pull request on every pass, and GitHub's rate limit has bitten before (CLR-466).
