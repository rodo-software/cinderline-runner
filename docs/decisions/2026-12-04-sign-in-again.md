# Decision 2026-12-04-sign-in-again

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-357 ("How does a user log in to Claude again? With the cli command for a subscription login"); built in CLR-357. Amends the Settings line of point 8 of [2026-11-30-runner-wide-credentials](2026-11-30-runner-wide-credentials.md).

## Decision

1. **Settings' Model keys section shows the `login CLIENT` command for each client of `client.RunnerLogins` also while the runner is signed in**, under "Signed in", with "To sign in again, or to another account, type this in a terminal". Not signed in, it shows the command as before; while Docker does not answer, it shows no command, as before.
2. Not changed: signing in again is the same `login CLIENT` (or `login CLIENT --project KEY`), which overwrites the sign-in on its volume; the Setup's cards and a project's page already show their command in every state.

## Reason

A sign-in is never tested (2026-11-09-client-detection), so an expired one still shows "Signed in", and the page then gave no way to sign in again.
