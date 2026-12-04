# Decision 2026-12-04-github-merge-method

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-354 (answer A); built in CLR-354.

## Decision

1. **On GitHub the runner merges with the first method the repository allows**, in the fixed order squash, merge commit, rebase. It reads `allow_squash_merge`, `allow_merge_commit` and `allow_rebase_merge` from `GET /repos/{owner}/{repo}` before each merge request, and uses the method for the auto-merge mutation (`SQUASH`, `MERGE`, `REBASE`) and for the direct merge after a "clean status" refusal (`squash`, `merge`, `rebase`).
2. When GitHub leaves the fields out, the runner keeps squash. GitHub's documentation for "Get a repository" says the merge-related settings need `contents:read` and `contents:write`, and its schema marks all three as optional. The same goes when none of them is true: GitHub then refuses, as before.
3. There is no config option and no setting per project.
4. Forgejo and GitLab keep squash, until someone reports a repository there that refuses it.

## Reason

A GitHub repository with squash merging turned off refused every merge, so the issue ended Blocked, and the agent cannot change that setting. With a merge commit or a rebase, every commit of the agent lands on the base branch instead of one commit per issue. An owner who turned squash off chose that history.
