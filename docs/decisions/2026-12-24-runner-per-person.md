# Decision 2026-12-24-runner-per-person

- **Status:** Accepted; built in CLR-557.
- **Date:** 2026-12-24
- **Source:** Willem on CL-1112 (2026-12-23, the feature *Own tickets and own runners in a shared workspace*). The runner's side of app decision 2026-12-23-runner-per-person (CL-1120, CL-1122), whose contract is copied to [`docs/runner-api/openapi.yaml`](../runner-api/openapi.yaml).
- **Changes:** the texts of points 2 and 7 of [2026-12-05-one-active-runner](2026-12-05-one-active-runner.md), which said that only one runner runs a project. The rest of that record stands.

## Decision

1. **A runner token belongs to one person in one project.** A project has one runner per person, and each works on its person's issues only.
2. **One active instance per runner token stays:** the instance id, the `423`, standing by and the `leaving` poll are unchanged.
3. **The app decides all of it by the token.** The runner does not know or check whose token it holds, and its behaviour and error codes (`runner_token_in_use`) do not change; only its texts do.
4. **What the texts say.** One runner token is for one runner. A new token, made on the project's Runners page in Cinderline by whoever works in the project, moves that person's runner to this machine and stops their other one. Colleagues' runners are not affected.

## Reason

A run uses the subscription, keys and machine of whoever owns the runner. In a shared workspace nobody's issues should spend a colleague's, and nobody should wait for a colleague's machine.
