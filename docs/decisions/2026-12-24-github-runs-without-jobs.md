# Decision 2026-12-24-github-runs-without-jobs

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem's answer A in CLR-583 (audit CLR-556, finding 29); built in CLR-583.
- **Changes:** point 2 of 2026-12-05-github-actions-fallback (which conclusions are failed), and point 4 of 2026-12-20-merge-check-findings (the requests of the Review upkeep, the merge wait and tidying on GitHub).

## Decision

1. **A completed GitHub workflow run that failed without a failed job is one failed check**, with the run's name (its path when GitHub leaves the name empty), its conclusion as the description, and its page. It has no log.
2. **Every conclusion but `success`, `neutral` and `skipped` is failed**, on check runs, jobs and workflow runs alike: so `action_required`, `startup_failure` and `stale` too, and any GitHub adds later. No record had left those out on purpose.
3. **Where the check runs can be read (a classic token), the head's workflow runs are read too, but only when no check run or commit status is running or failed** (Willem's A): one request more (`GET /actions/runs?head_sha={sha}`) for each read of a pull request that would else count as green, by every caller of `MergeState`. Only their failures are used. A 404 there is taken as a GitHub without Actions; any other error is an error, never "no failure".
4. On the Actions fallback (a fine-grained token) the workflow runs were read already: no extra request.

## Reason

A workflow run GitHub could not start has no jobs and no check runs, so neither token's read showed it, and on a base branch without protection the runner then merged directly. Checked on 2026-12-24 against GitHub's public API: `microsoft/vscode` runs 51435416492 and 49058091895 (`startup_failure`) and 51468435732 (`action_required`) have 0 jobs, and the check runs of their heads list only another app's. The second has an empty name.

Reading the workflow runs always would show such a failure beside others at once, for a request on every read; GitHub's rate limit has bitten before (CLR-466), so the runner pays it only where the answer can change what it does.

## Known limits

- `action_required` often means that a person must approve the run, which an agent cannot do. It is still failed, as otherwise the runner would merge without CI.
- What GitHub Enterprise Server answers with Actions turned off was not checked; the 404 is an assumption.
