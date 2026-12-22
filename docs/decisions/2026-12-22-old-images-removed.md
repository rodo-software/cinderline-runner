# Decision 2026-12-22-old-images-removed

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-541, answer A to both questions (when, and which images). Built in CLR-541.

## Decision

1. The daemon removes old images once per start, the first time Docker is fine, not in `update --refresh`.
2. It removes the proxy images (`cinderline-proxy:<hash>`) and the default images (`cinderline-default:<hash>`, and the published one pulled by digest) of other versions of the runner: all but the ones its own binary uses.
3. It never uses `--force`, so an image a container uses stays. A failure is a warning in the log.
4. A published default image with a version tag stays, as the README has projects' compose files name one. Images of compose files, pulled or built, are left alone.

## Reason

1. `update --refresh` runs while the old daemon still works. Docker protects an image only while a container uses it, so between two turns the refresh would delete the images the old daemon needs next: it would build them again and leave them behind once more, or a turn would fail. At the start the old daemon has ended.
2. Each changed proxy source or default Dockerfile left an image behind until `uninstall`, and with auto-update on nobody sees it until less than 5 GB is free and the projects stop. A proxy image is about 7.5 MB; the default image is the large one, so removing only proxy images would hardly help.

## Known limits

- Docker is not "fine" with less than 5 GB free, so a runner that starts in that state removes nothing until space is freed another way.
- An older version of the runner, once installed again, builds or pulls its images again. So do two runners of different versions that share one Docker.
- A compose file that names the published default image by digest has it pulled again after a start.
- Rebuilding a project's agent image leaves the previous one untagged; the runner does not remove those.
