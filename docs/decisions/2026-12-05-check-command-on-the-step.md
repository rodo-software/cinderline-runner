# Decision 2026-12-05-check-command-on-the-step

- **Status:** Accepted
- **Date:** 2026-12-05
- **Source:** Willem on CLR-364 and CL-605 (app decision 2026-12-05-check-step-carries-the-command); built in CLR-364. Amends [2026-11-16-check-step](archive/2026-11-16-check-step.md).

## Decision

1. **The check runs the `check_command` of its `check` step**, the project's command when the app sent the step. A step without it (an app from before CL-605) runs the poll's `check_command` from the run's start, as before. With neither, the check does not start: `not_started` with `no_check_command`, as before.
2. **It stays the one field of the app's answer that becomes a shell command.** It was already the app's value, from the poll; it now also arrives on the step, and still runs only through `sh -c` in the agent's sandbox, without credentials, client state or tools.

## Reason

The runner kept the command from the run's start while the app chose between check and publish from the project's live value. A command added during a run got a `check` step the runner answered `no_check_command`, and the run failed.
