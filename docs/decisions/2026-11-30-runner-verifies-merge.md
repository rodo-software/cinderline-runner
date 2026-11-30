# Decision 2026-11-30-runner-verifies-merge

- **Status:** Accepted
- **Date:** 2026-11-30
- **Source:** Willem on CL-506 (app feature "App texts as data: translatable, and no logic on text", answer 4: C), built in CLR-346. The app's side is CL-520.

## Decision

1. **The runner's own verification alone decides a resolve step.** A merge is kept when `verifyMerge` holds (a clean tree, the base and the branch's old head both ancestors of HEAD, no conflict markers in the conflicted files) and undone and reported as `not_verified` otherwise. No marker in the agent's final message is read: the "Blocked" first line of 2026-11-07-solo-team-resolves-merge-conflicts is gone.
2. **A verified merge under a "Blocked:" line is kept,** and CI judges it. Willem accepted this one changed case in CL-506.
3. **A publish with conflicts gives only the files as its `reason`.** The agent's whole message already reaches the app as the resolve step's `report`, and the app posts it.

## Reason

No logic may depend on a sentence someone wrote: an agent that writes to people in Dutch may write "Geblokkeerd:", and the marker is then missed. The prompt tells the agent to run `git merge --abort` when it cannot resolve, and `verifyMerge` catches that, as it catches a half-done merge.
