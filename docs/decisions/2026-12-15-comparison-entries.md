# Decision 2026-12-15-comparison-entries

- **Status:** Accepted
- **Date:** 2026-12-15
- **Source:** Willem, CL-757 (the feature "Agent comparisons", planned 2026-12-13) and app decision 2026-12-13-agent-comparisons with its contract change CL-771; built in CLR-431, the first ticket of the feature "Agent comparisons (runner side)". Isolation and the judge's checkout are later tickets.

## Decision

1. **An entry's branch starts from the job's `start_commit`.** When the forge has no `cinderline/<REF>` yet, the clone's new branch starts from that commit (7 to 64 hexadecimal characters, checked before git sees it) instead of the base's tip; a branch the forge has is continued as for any job. A commit the bare clone lacks after its fetch ends the run before it starts: a `not_started` error with code `start_commit_missing` and `commit` as the job gave it, and the clone just made is removed.
2. **`workspace.start`.** Whenever Prepare created the branch, from the start commit or from the base's tip, the run's first `next` request carries the full hash it started from, also for a job without `start_commit`: the app makes the first entry's start the comparison's.
3. **No base merge into an entry.** With `start_commit`, the catch-up merge before the first step is skipped; a `push_only` publish merges nothing either. The base is still the project's: the CI files guard and the push scan compare with it as on every push.
4. **`push_only` publish.** Commit what the clone holds, then push with the secret scan and the CI files guard, tried as every publish is; no base merge, no pull request, no merge, no forge call. It is `unchanged`, without a push, when the branch has the start commit's files; else `published` with `commit`, `compare_url` (the forge's compare page from the start commit's full hash to the branch) and `diff` (`files`, `insertions`, `deletions` as `git diff --shortstat` counts them, read with `diff-tree --numstat`, and `commits` since the start). The start is the job's `start_commit`, else the commit this run created the branch from; a run with neither compares with the base as a publish does and sends no compare page or diff.
5. **Compare pages.** GitHub and GitHub Enterprise, and Forgejo and Gitea: `<repo>/compare/<start>...<branch>`; GitLab: `<project>/-/compare/<start>...<branch>`; Bitbucket Cloud: `<repo>/branches/compare/<branch, escaped>%0D<start>`. Each forge builds its own (`Forge.CompareURL`), asking the forge nothing.
6. **Assumption, open to Willem's veto:** no catch-up merge into a branch Prepare just created from the base's tip, for any job. The merge could only add base commits pushed in the seconds since the clone, which on a comparison's first entry would be newer than the start it reports; any other job gets them at its publish's base merge.

## Reason

A comparison is an experiment: every entry must start from the same commit and hold only its own team's work, so the results can be compared, and nothing is merged until a person adopts one entry (app decision 2026-12-13-agent-comparisons). Every behaviour hangs on an optional field, so a job or step without them runs as before.
