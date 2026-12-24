# Decision 2026-12-24-pull-request-with-another-target

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem, on finding 21 of audit CLR-556, round 2 (CLR-586): "A, and warn the user of the branch change and that manual action is required". The app's half is CL-1144, app decision 2026-12-24-base-changed-goes-to-a-person.

## Decision

1. **The runner leaves an open pull request alone when its target is not the project's base branch**, whichever of the two changed, with auto-merge on or off: it merges no base into the branch, opens no second pull request and asks for no merge.
2. **It reports it** with the reason code `base_changed` and both branches (`target`, `base`), as a Review fact, a publish report or a merge check. The app moves the issue to Blocked and tells the user what to do by hand.
3. **The agent's own work is still pushed** by a publish, without the base.
4. **A merge the forge has scheduled on it is cancelled**, or the forge would still merge it into the old base.
5. **Of several open pull requests of one branch, the one into the base is used.**

## Reason

The runner found a pull request by its branch only. After a project's base moved from `main` to `develop`, it merged `develop` into branches whose pull request still targeted `main` and asked for their merge, so unreleased work landed on `main`. Only a person knows which of the two branches the work belongs on.

## How

- The publish step reads the target before each base merge. While the forge does not answer, it pushes the work without the base and tries again.
- **The base merge at the start of a run on a continued branch has the same guard.** CLR-586 did not name it, but the work it merges in would be pushed with the agent's.
- The cancelled merge stays owed, in memory, so the upkeep asks for it once the target is the base again, also when the branch is not behind.
- A cancel is tried 3 times. When it keeps failing that is only logged, and the pull request is reported all the same.
- A merge check without a known base branch is answered `unknown`, never with a conflict.

## Known limits

- With several open pull requests, a merge scheduled on one that is not used stays scheduled.
- After a restart of the runner the owed merge is forgotten: a branch that is not behind the base is then merged by a person or by the issue's next run.
- The target is not read again while a publish waits for a merge it asked for; the upkeep sees a change.
