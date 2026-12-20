# Decision 2026-12-20-merge-check-unknown

- **Status:** Accepted
- **Date:** 2026-12-20
- **Source:** Willem, 2026-12-20, CL-899 (app decision 2026-12-20-merge-check-notes, point 4); the contract in CL-903; built in CLR-482.
- **Changes:** the runner's side of app decision 2026-12-10-check-merge-status, where a ref the runner could not read was left out.

## Decision

1. **A merge check the runner cannot read is answered `unknown`, with its reason,** in the next poll's `merge_checks`, instead of being left out. The app writes the note; the runner only reports the fact.
2. **The codes** (the contract's `TextCode` table), each with the error as the runner logs it as its `error` value and its English sentence as `reason`:
   - `no_forge`: "The runner has no forge for this project: :error". `Project.Forge` failed (no repository, no token, a forge kind or address it cannot use): every listed issue ref is answered so.
   - `merge_state_unread`: "The runner could not read the pull request on the forge: :error". `MergeState` failed for that ref (token refused, forge down).
3. **The reason is sent as a review fact's:** redacted, every URL replaced by `<URL>`, the text clipped to 2,000 characters, and the code and values dropped when their strings exceed that cap (`internal/cinderline`).
4. **Still left out:** a ref that is no issue ref, and every ref once the context is done: the runner is stopping, and no answer is the truth then. The warning in the runner's log stays.
5. **Needs an app that has CL-903:** an older app refuses the whole poll with 422 on `unknown`.

## Reason

Willem decided the reason belongs on the issue: with no answer, the person learned only that the check found nothing. The runner holds no text for people on an issue, so it sends the code, values and English fallback, as for a review fact's reason (decision 2026-12-01-runner-text-codes).
