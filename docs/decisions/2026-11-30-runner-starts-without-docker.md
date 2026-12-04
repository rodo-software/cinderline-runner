# Decision 2026-11-30-runner-starts-without-docker

- **Status:** Accepted; point 3, and point 1 where the project loops wait for Docker, superseded by decision 2026-12-04-docker-watched
- **Date:** 2026-11-30
- **Source:** Willem on CLR-327, question 3, answer A (feature "First-run setup on macOS"); built in CLR-328.

## Decision

1. The runner's page comes up whatever Docker's state is. This replaces decision 2026-11-08-docker-prereq for `service install` and `run`: `service install` no longer checks Docker, and `run` neither fails on a missing `docker` command nor waits for Docker before it starts its local API and its page.
2. The daemon checks Docker itself, at start and then every 10 seconds until it is fine, with the one check `add` and `add-repo` make (`environment.CheckDocker`): installed, answering, Engine 26.0 or later, at least 5 GB free. Its states are `not_installed`, `not_running`, `too_old`, `low_disk` and `fine`, plus `unchecked` when the free disk cannot be measured, and `checking` before the first answer.
3. No project loop and no agent CLI update starts until Docker is fine; then they start by themselves, without a restart. Once fine, the daemon stops checking: a Docker that goes away later fails the runs as before.
4. The status (local API `GET /status`, the page's `/api/status` and its stream) carries `docker`: the state and, unless it is fine, one plain sentence that says what to do. `cinderline status` prints the sentence, and the Overview shows it under "Needs you".
5. `add` and `add-repo` keep failing at once unless Docker is fine.

## Reason

A new user who has not installed or started Docker Desktop got a terminal error and no page. The page must always come up, so that it can explain what is missing.
