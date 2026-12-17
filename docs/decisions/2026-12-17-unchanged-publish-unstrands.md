# Decision 2026-12-17-unchanged-publish-unstrands

- **Status:** Accepted
- **Date:** 2026-12-17
- **Source:** Willem, answer B on CLR-472 (audit CLR-455 finding 12), after the runner verified the case with real git and showed the reset alone does not close the finding's scenario.

## Decision

1. **An unchanged publish puts the clone back on the head from before its base merge** (`Workspace.Reset`): remember the head before `MergeBase` and reset to it on `unchanged`.
2. **Tidying does not push a stranded clone whose branch's pull request is merged or closed**, nor one whose state cannot be read; only an open pull request or none is pushed. The guard is the review upkeep's (`open || state == ""`).

## Reason

Audit CLR-455 finding 12: `attempt` merges the base into the clone and reports "unchanged" when the files equal the base, without pushing. After a squash or rebase merge the branch head is not an ancestor of the base, so the merge makes a real merge commit no remote branch has: `Stranded` lists the clone and the next tidy pushes the branch back to the forge, with nothing new in it and no pull request.

The finding proposed the reset alone, with tidying's rule unchanged. Verified with real git before building: the reset un-strands the clone only when the forge keeps the branch after merging; with the branch deleted — the finding's own scenario — the head from before the merge is in no remote branch either (its tracking ref was pruned, the squash commit lacks its history), so the clone stays stranded and tidy still pushes it back. Willem chose B: the reset, plus the guard the review upkeep already has, so a merged branch is never pushed again, as the archived 2026-11-07-publish-resilience point 3 says.
