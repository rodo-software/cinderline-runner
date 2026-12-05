# Decision 2026-12-05-github-actions-fallback

- **Status:** Accepted
- **Date:** 2026-12-05
- **Source:** Willem in CLR-365; built in CLR-365.

## Decision

1. When GitHub answers the check runs of a pull request's head (`GET /repos/{o}/{r}/commits/{sha}/check-runs`) with **403**, the runner reads the head's GitHub Actions instead: `GET /actions/runs?head_sha={sha}` (100 to a page, 10 pages at most, as the check runs) and, per workflow run, `GET /actions/runs/{id}/jobs` (its latest attempt, the first 100 jobs).
2. A job not `completed`, or a workflow run not `completed`, counts as running. A job concluded `failure`, `timed_out` or `cancelled` is a failed check with the job's name, its `html_url` and its id, so its log is read from `/actions/jobs/{id}/logs` as before.
3. Any other error of the check runs stays an error. If the fallback fails too, its error is returned: a refusal is never read as "no checks", or the direct merge (2026-12-04-github-merge-without-protection) would merge without CI.
4. The commit statuses are read as before.
5. No log line for the fallback: the Review upkeep reads the merge status of every Review issue on each poll.

## Reason

Fine-grained personal access tokens cannot have a "Checks" permission: GitHub's docs for "List check runs for a Git reference" (read 2026-12-05) name only GitHub App tokens, and the endpoint answers a fine-grained personal token 403 ("Resource not accessible by personal access token"). Since the runner waits for the checks itself and merges directly (CLR-355, CLR-356), that 403 broke every publish of a trusted team on such a token. Actions and commit statuses are readable with "Actions: read" and "Commit statuses: read". The limit: on a fine-grained token, check runs of apps other than GitHub Actions (Vercel, CodeQL, ...) are not seen; a classic token (`repo`) still reads them.
