# Decision 2026-12-22-side-branches-saved

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, answer A on CLR-502 (audit of 2026-12-22).

## Decision

1. **Before an issue's clone is deleted or replaced, its side branches are saved in the runner's copy of the repository**, the bare clone in the project's repo volume, as `refs/kept/<REF>/<branch>/<commit>`. The log names the refs. They are never pushed to the forge.
2. **A side branch** is a local branch with commits that neither a remote branch nor the issue's own checked-out branch has.
3. **A side branch does not keep the clone.** Only a failed save does, as a failed push does.
4. **Local branches only**, no tags or stashes (the issue's recommendation, open to Willem's veto).

It covers every deletion of an issue's clone: tidying, a fresh clone for a run or for the review upkeep, and the choice `keep_forge` for a diverged branch. A Project Manager's or a judge's clone is only read and stays out.

## Reason

`Stranded` looks at `HEAD` only and a push carries the issue's branch only, so commits on another local branch were deleted with the clone.

- **Keeping the clone** (the issue's proposal, answer B) blocks the issue: no fresh clone for a run or the review upkeep until a person removes the branch inside a Docker volume. A harmless backup branch from before an amend has the same effect.
- **Accepting the loss** (answer C) cannot be undone; a log line does not bring the commits back.

## Consequences

- Nothing cleans the saved refs up.
- The push scan does not see them, and other runs of the project can read them: the repo volume is mounted read-only in their containers, except an entry's or a judge's.
- The commit is in the name because a later clone may have a branch of the same name, which must not replace the saved one.

## Getting a branch back

The log line "side branches saved in the runner's copy of the repository" names the refs. `docker volume ls` shows the project's repo volume, `cinderline-<project>-repo`. With its name as `VOLUME` and a saved ref as `REF`, in a clone of the repository:

```sh
docker run --rm -v VOLUME:/repo:ro alpine/git -C /repo for-each-ref refs/kept
docker run --rm -v VOLUME:/repo:ro alpine/git -C /repo bundle create - REF > kept.bundle
git fetch kept.bundle REF:refs/heads/NEW-NAME
```
