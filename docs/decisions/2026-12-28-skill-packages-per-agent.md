# Decision 2026-12-28-skill-packages-per-agent

- **Status:** Accepted
- **Date:** 2026-12-28
- **Source:** Willem, answers 1 and 2 on CL-1340; the app's record is 2026-12-28-built-in-packages-configurable (contract change in CL-1352). This is the runner's part, CLR-622. Amends 2026-11-26-skill-package-mounts and point 5 of [2026-12-16-bundled-skill-packages](2026-12-16-bundled-skill-packages.md), where they give every turn of a run every package.

## Decision

1. **Each agent gets its own packages.** An entry of the job's `team.agents[]` may carry `skills`, names out of the job's `skills`. Every turn of that agent, of a `run` or a `resolve` step, on a new or a resumed session and on every client, mounts and loads only the loaded packages it names.
2. **Left out: all of them,** as from an app before the field. **Empty: none.**
3. **A name that is not among the loaded packages is ignored.** It never fails a turn.
4. **Once per run stays once per run.** Every package of the job is checked, fetched and reported in `workspace.skills` for the run as a whole, whichever agents get it, and the host policy that may refuse it is still the strictest of the whole workflow's.
5. **Library skills go to every agent.** The logged check for a library skill with the name of a package's skill stays on all packages of the job.

## Reason

Willem wants an admin to be able to give one agent of a workflow ponytail and another one not. The app makes that choice; the runner follows the list it sends and decides nothing.

## Known limit

The log line of point 5 can name a clash that an agent's turn does not have: in Gemini CLI and OpenCode, an agent without the package gets the library skill of that name. The same holds for the line about two packages with a skill of one name.
