# Decision 2026-12-24-page-refuses-while-stopping

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem, on CLR-589 (audit CLR-556, round 2, finding 31): "A: as proposed". Built in CLR-589.
- **Changes:** point 1 of 2026-11-28-web-remove-project ("If the daemon stops first, these stay").

## Decision

1. **While the runner is stopping, the local web page refuses every change before anything is saved.** Stopping includes the time it waits for its last run, for a stop or an update. The answer is `503` with a message in the page's language: the runner is stopping, nothing was changed, try again once it runs again.
2. **Viewing keeps working,** and so do stop, drain and update, which belong to the stopping itself. The CLI works as before.
3. **A change that was saved just before the stop began counts as done.** The page answers success and the next start takes the new config. The clean-up of a project it removed or renamed still happens: the stopping runner does it once every loop has ended, before the process exits.

## Reason

The page saved the change first and reloaded after, and a stopping daemon refuses the reload. So the page showed an error for a change that was made, and a removed project's tokens and Docker volumes stayed for good, as a second try answered 404.

## Assumptions, open to Willem's veto

- "Every change" includes the ones that need no reload: rotating the CA, and making and closing a setup code. `cinderline rotate-ca` and `cinderline setup-code close` still work meanwhile.
- A stop also finishes the clean-up of a project removed or renamed on the page before the stop began, which until now it left behind. Both are the same background task.
- A stop waits for this 30 seconds at most, also for a change that is still being saved, so a Docker that hangs does not hold it.

## Known limits

- When the 30 seconds pass, Docker does not answer or the process is killed, what was not removed stays, and no later start removes it. The log line of the removal names the `docker volume ls --filter label=…` that lists the volumes.
