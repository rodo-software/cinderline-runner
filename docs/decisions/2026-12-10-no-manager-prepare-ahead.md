# Decision 2026-12-10-no-manager-prepare-ahead

- **Status:** Accepted
- **Date:** 2026-12-10
- **Source:** Willem, CLR-412, option C of three ("C: stop here"); the options were proposed by Claude.

## Decision

1. **The runner does not prepare the Project Manager's workspace ahead.** It reads nothing from the poll answer's `manager_watched` (CL-669). The field is in the copied contract, and an app that sends it changes nothing in the runner.
2. A manager run prepares as before, when its job arrives (`prepareRun`, with the in-place refresh of [2026-12-09-manager-clone-per-conversation](2026-12-09-manager-clone-per-conversation.md)).

Rejected:

- **A: warm and reuse.** While the chat is watched, the runner would prepare every 5 minutes: base, mirror fetch, environment and tools mount, extra and linked repositories. A manager run within 5 minutes would reuse those results, saving about 4 container starts (roughly 1.5 to 4 s on macOS). The cost: a run could use a tools mount and linked code up to 5 minutes old, where today every run checks (CLR-317) and fetches anew.
- **B: warm only.** The same warm-up, but every run redoes all of it. This gains only on a cold start (a new image or CLI version, a big fetch).

## Reason

`manager_watched` covers the whole project, not one conversation, and each conversation has its own clone (2026-12-09-manager-clone-per-conversation). So the clone, the part the issue expected most of the gain from, cannot be prepared ahead: the runner does not know which conversation asks next, and a new one has no clone yet. What could be prepared ahead does not depend on the conversation. It ends up in Docker images and volumes, which each run checks again anyway, so warming it gains a few seconds at most, and only by giving up freshness. That is not worth the code.
