# Decision 2026-12-27-check-change-facts

- **Status:** Accepted. The two names are an assumption, open to Willem's veto.
- **Date:** 2026-12-27
- **Source:** Willem, on CL-1363 (question 2, answer B). Built in CLR-631.

## Decision

1. **The runner tells the check what the branch changed,** in two environment variables of the `check` step's container, for a ticket and for a sub-issue:
   - `CINDERLINE_BASE_COMMIT`: the full hash of the merge base of the checked commit and the project's base branch.
   - `CINDERLINE_CHANGED_FILES`: the paths that differ between the two, one per line, with deleted files and both names of a renamed one.
2. **The project's script decides what to do with them.** The runner skips nothing itself, and a script that ignores them runs as before.
3. **The whole branch counts,** at every check again, also after a fix turn. Files that came in with a merge of the base do not.
4. **A fact that cannot be given is not set,** never empty and never cut, and the check runs all the same. Set but empty means one thing: nothing changed. Both are left out when the base cannot be read or shares no commit with the branch. The list alone is left out when it is over 32,000 bytes, when a path has a newline (one per line would lie about it) or when a path is not UTF-8 (Docker would change it).
5. **The runner compares in its own copy of the repository,** where the base is as it fetched it, never in the clone, whose refs and config an agent can write. The checked commit is fetched there as for a push. The clone gets nothing, so an entry of a comparison still sees no other branch.
6. **Only the check gets them,** not the agents' turns. The runner API does not change.

## Reason

The check was the largest part of a ticket's time in a small sample, 42%. A script that wants to skip what a change cannot affect had to find the base branch itself: one project's script compared with `main` while its tickets start from `dev`, so every check ran 23 browser test files for nothing. The runner knows the base for certain. A wrong fact would skip tests that had to run, so a missing one is better than a doubtful one.

The limit is what fits on every system the runner supports: Docker's command carries the value in its environment, where Windows allows 32,767 characters per variable (Linux 128 KiB).

## Known limits

- The base is not fetched again for the check. A base that only moved on the forge has the same merge base, as its new commits reach the branch only through the runner's own fetch.
- A list over the limit, some hundreds of files, means the script has to run everything.
