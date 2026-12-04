# Decision 2026-12-04-docker-watched

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CL-542 (the runner starts Docker itself rather than only alerting), the app side built in CL-590 (app decision 2026-12-03-runner-docker-down); built here in CLR-352.

This supersedes point 3 of decision 2026-11-30-runner-starts-without-docker, and point 1 where it says that the project loops wait for Docker.

## Decision

1. **Docker is watched for as long as the daemon runs.** Every 10 seconds: while Docker is fine, only whether it answers (`docker version`); else the whole `environment.CheckDocker` (engine version, free disk), so that runs at start and each time Docker comes back. The status (local API, the page's stream, `cinderline status`, "Needs you") follows it both ways.
2. **The runner starts Docker itself, once per outage**, when it finds `not_running`, never for `not_installed`, `too_old`, `low_disk` or `unchecked`. Docker Desktop (its context `default` or `desktop-*` on macOS and Windows, its `docker-desktop.service` user unit on Linux): `docker desktop start --detach` (Docker Desktop 4.37 or later), else on macOS `open -g -a Docker` and on Windows `Docker Desktop.exe` from `%ProgramFiles%\Docker\Docker`. Linux rootless Docker (a `docker.service` user unit): `systemctl --user start docker`. Linux system Docker (needs sudo), Colima, OrbStack and the rest: no attempt, the sentence says what to run. If Docker still does not answer 2 minutes after the attempt, the sentence says the start did not help, with what the start or the check after it said (`docker_start_failed`). The next attempt comes only after Docker was fine and stopped again. To keep Docker off, a person stops the runner; there is no setting. The attempt is logged once, its outcome as the next state.
3. **The project loops start and poll whatever Docker's state is, and take no work while it is not fine.** Such a loop offers no slot (no `idle`, `manager_idle` or `provider_places`), does no Docker work (no cleanup of what an earlier process left, no tidy, no upkeep pass, no client detection or model list, no agent CLI update), and reports one error of kind `docker` without an issue, its message the state's sentence with its code (`docker_not_installed`, `docker_desktop_not_running`, `docker_daemon_not_running`, `docker_too_old`, `docker_low_disk`, `docker_unchecked`, `docker_start_failed`). That error replaces the `not_started` errors and start holds of its runs. The poll after Docker is fine again offers the slots; the clients are detected again then.
4. A loop whose clients could not be built because their sign-in checks need Docker (a project started while Docker was down) is drained and built again once Docker is fine, as a reload does; the others go on.
5. A run in progress when Docker stops fails as before. No pause and resume.

## Reason

A runner that started without Docker did not poll, so the app showed it as gone and could not say why; one whose Docker stopped later failed every run and showed nothing. Starting Docker itself fixes the common case, a stopped Docker Desktop, without a person; the app pushes to the admins on the `docker` error for the rest.
