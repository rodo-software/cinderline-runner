# Decision 2026-12-27-off-github

- **Status:** Accepted. What is marked *(assumption)* Willem did not decide; each one is open to his veto.
- **Date:** 2026-12-27
- **Source:** Willem, on CLR-629. The full design is the spec of the feature "Off GitHub: private source and our own download site" in Cinderline. Each of its tickets adds its part below. Built so far: the checks (CLR-633) and the default image (CLR-634). The release and the mirror still run over GitHub until their own tickets are merged.

## Decision

1. **Anyone can download the runner,** without a login.
2. **The downloads are on a site of Willem's own,** not on a public Forgejo repository or object storage: `https://downloads.cinderline.dev` *(assumption: the address)*.
3. **It is a static site** on a server he already runs, over https, without code on the server.
4. **One last release on GitHub** takes the installed runners across. From then on GitHub holds an empty shell without source, deleted once every runner has moved.
5. **Linux compiles and analyses for macOS and Windows** on every pull request. Willem runs the full tests on his Mac before a release. No tests run on Windows any more.
6. **Every machine builds the default image itself,** from fixed versions. The image is no longer published.
7. **Forgejo builds a draft release, Willem publishes it** with one command on his Mac.
8. **New versions get a closed licence.** Versions already released keep FSL.
9. **The manual is on the download site,** and people get in touch by email, at hello@cinderline.dev.

### The site's layout *(assumption)*

It is the contract between the publish command, the install scripts and the runner.

| Path | What |
|---|---|
| `/` | Front page: the install lines, the current version, a link to the manual, the email address |
| `/manual` | The manual of the current version |
| `/install.sh`, `/install.ps1` | The install scripts |
| `/releases/v<version>/` | The six archives, `checksums.txt` and `release.json`; never changed once published |
| `/releases/latest/` | The same files of the current version |

### What is checked where (CLR-633)

| What | Where | When |
|---|---|---|
| gofmt, `go vet`, `staticcheck`, `go test -race`, `govulncheck` | Forgejo's `ci`, on Linux | each pull request and push to main |
| `go vet` and `staticcheck` with `GOOS=darwin` and `GOOS=windows`, test files included | Forgejo's `ci`, on Linux | the same |
| A build of the six release targets, `CGO_ENABLED=0` | Forgejo's `ci`, on Linux | the same |
| The full tests on macOS | Willem's Mac | before a release |
| The tests on Windows | nowhere | |

- `.github/workflows/ci.yml` and the draft `docs/ci/platforms.yml` are deleted.
- The checks for macOS and Windows are steps of the job that `mirror` already waits for, so main reaches GitHub only when they pass too.
- `go vet` and `staticcheck` run for one architecture per system: the code has no file for a single architecture, and the builds cover both.

This replaces the parts about GitHub's checks and snapshot build in 2026-11-05-ci, 2026-11-12-ci-speedups and 2026-12-15-windows-ci.

### The default image (CLR-634)

1. **Fixed sources.** `images/default/Dockerfile` names its base image and every image it copies from by version and digest, the digest of a list with linux/amd64 and linux/arm64. Node comes from its own image, at an exact version, instead of through NodeSource's setup script, which ran as root as the network gave it. A test refuses an image without a digest and a download that goes into a shell. The file's header says how to move a version forward.
2. **Debian's packages may differ** between machines, by the day of the build. That is accepted.
3. **Always built.** The pin and the pull are gone, and so is the workflow that published the image. The runner builds `cinderline-default:<hash of the Dockerfile>` when Docker does not have it. A failed build stops the run, and the next poll tries again.
4. **A fixed name for compose files:** `cinderline-default:local` *(assumption: the name)*. Every time the runner builds or checks its default image it points this name at it, and it does so before it uses any project's compose file. Two runners of different versions on one Docker share the name; the last one to build or check wins.
5. **Old images.** The removal at the start still knows the published image pulled by digest, and never removes the fixed name. It first points that name at its own version's image. While that image is not built yet, it leaves the old `cinderline-default:<hash>` images for the next start. A published image with a version tag stays *(assumption)*, as a compose file may still name it. `uninstall` removes them all.

This replaces 2026-11-24-default-image-amd64 and amends points 2 and 4 of [2026-12-22-old-images-removed](2026-12-22-old-images-removed.md).

## Reason

Willem wants to stop using GitHub, keep the source private and give out the runner from a place of his own. The reasons for his answers are those that came with the options he chose.

- **1 to 4:** a private Forgejo repository shows its releases only after a login, and every installed runner has GitHub's address compiled in. So the downloads need a public place, and the installed runners one more release from the address they know.
- **1:** without a login the install line and auto-update stay as they are, and no credential has to be handed out, stored and withdrawn. The program is public today, and does nothing useful without a Cinderline account and a runner token.
- **2 and 3:** the public never touches the git server that holds the source, and no paid outside service is added. The CloudPanel server that runs ember.rodo.nl is the least work, stays apart from the app, and the site can move later through DNS.
- **5:** without GitHub there are no macOS and Windows machines for the checks. What does not build there still fails on its pull request, and macOS, the system Willem uses himself, still gets the full tests. A Windows machine can be added later without redoing anything.
- **6:** the pin had not matched the Dockerfile for weeks and publishing failed, so every machine already built the image, from loose versions. Fixed versions keep what agents run in from changing unseen, without a registry to keep up.
- **7:** a workflow on any branch can read Forgejo's secrets, so a key there that can publish would let a branch an agent wrote put a program on users' machines. The command also makes the tests on his Mac part of every release.
- **8:** it fits a private source; "source available" would no longer be true.
- **9:** users read the manual and report problems on GitHub today. Published with each release, the manual always matches the version people get.
- **The fixed name** replaces the ghcr.io image the README had compose files use. It is not `latest`: Docker Compose pulls that tag again although the image is there. It has no registry in it, and on Docker Hub such a name belongs to Docker's official images, so nobody else can publish one under it.
- **Moving the name before the removal:** during an update the old runner's last turns point the name at the old image again. Removing that image's other tag would keep the image, and it would have no name at all once the fixed name moved on, so nothing would ever remove it.

## Known limits

- A fault that shows only when the code runs on Windows reaches users first.
- `govulncheck` runs for Linux only. GitHub also ran it on macOS and Windows, so a vulnerability in code that only those systems compile is no longer reported.
- Nothing checks `.goreleaser.yaml` itself before a release any more: the snapshot build did.
- Security fixes in PHP, Composer and Node reach the image only when someone moves the versions in the Dockerfile.
- An old image stays on a Docker that two runners of different versions share for as long as a container uses it, as before.
