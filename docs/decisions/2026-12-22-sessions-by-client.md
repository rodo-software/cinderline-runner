# Decision 2026-12-22-sessions-by-client

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-500, answer A. Built in CLR-500.

## Decision

At the start of a run, each session in the issue's note is checked on its own. One whose client is not the client the job gives its agent is left out: the runner does not hold it or report it in `sessions`. The other sessions are held and the run goes on in the clone. When none is left, the run prepares a fresh clone, as it does without a note.

This replaces the check of the lead's client alone, which refused the whole note.

## Reason

An agent can end a run on a lineup entry of another client (CLR-428), and the next run starts at the first entry again. The old check then also dropped the other agents' sessions (CLR-430) and the clone.

Deleting the check, as CLR-500 first proposed, was rejected. The app sends an agent with a reported session only the short follow-up or resume prompt. A session cannot resume in another client, so the runner would start a new one, and the agent would work there without its task.
