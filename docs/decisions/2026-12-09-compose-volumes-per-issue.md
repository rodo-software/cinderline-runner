# Decision 2026-12-09-compose-volumes-per-issue

- **Status:** Accepted
- **Date:** 2026-12-09
- **Source:** Willem, CLR-400, option A of four ("A: keep volumes per issue"); proposed by Claude. Amends 2026-11-06-container-per-turn ("a fresh MySQL is created for that turn and removed with it") and 2026-11-08-m6-environments / 2026-11-11-docker-compose-environment ("removed with `down -v`", "Recovery removes labelled compose volumes").

## Decision

1. **Containers stay per turn.** Every turn still starts the compose services and removes every container after it, the agent's, the proxy's and the services', so no process outlives a turn. The teardown is `docker compose rm --stop --force --volumes`: it removes the containers with their anonymous volumes and keeps the named ones. `up` adds `--remove-orphans`, which `down` used to do at teardown.
2. **Named volumes are the issue's.** The override labels each compose volume with the project and the issue. Their names were already per issue (the compose project is the issue's network name). They carry over between the issue's turns, its check, its later runs after a pause, and restarts of the runner; recovery (`Cleanup`) no longer removes them.
3. **They go with the clone.** `Environment.Drop(issue)` removes them. Tidy calls it when it removes an issue's clone (drop, expire, pruned for age or disk), after the clone's work is pushed and before the clone is deleted; while it fails, the clone and the note stay for the next tidy. A Project Manager run drops its volumes at its end with its clone. `cinderline remove`, `rename` and `uninstall` remove them by the project label.
4. **No contract change.** The app sends and the runner reports nothing new.

Rejected: keeping the service containers alive for the issue (B; option C of CSR-31, rejected then for the reason below, with a life cycle across runs, networks and restarts); a setup command the runner runs after every `up` (C; a new field from the app); no runner change, setup in the service image (D, what TE did in TE-381).

## Reason

On 8 December four TE runs lost the test databases and grants their first session made: every turn got a new MySQL, as 2026-11-06-container-per-turn accepted. That decision's reason is processes, a process left running could read the next turn's token; data carrying over is the same risk class as the clone, which already carries over. Keeping volumes fixes the state for every project that keeps it in a named volume, the way a compose database normally does, at a few lines, and holds for a resume after hours or a restart. State a service keeps outside a named volume (an image's anonymous `VOLUME`, its container layer) still starts empty every turn.
