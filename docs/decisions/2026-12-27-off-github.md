# Decision 2026-12-27-off-github

- **Status:** Accepted. What is marked *(assumption)* Willem did not decide; each one is open to his veto.
- **Date:** 2026-12-27
- **Source:** Willem, on CLR-629. The full design is the spec of the feature "Off GitHub: private source and our own download site" in Cinderline. Each of its tickets adds its part below. Built so far: the default image (CLR-634).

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

### The default image (CLR-634)

1. **Fixed sources.** `images/default/Dockerfile` names its base image and every image it copies from by version and digest, the digest of a list with linux/amd64 and linux/arm64. Node comes from its own image, at an exact version, instead of through NodeSource's setup script, which ran as root as the network gave it. A test refuses an image without a digest and a download that goes into a shell. The file's header says how to move a version forward.
2. **Debian's packages may differ** between machines, by the day of the build. That is accepted.
3. **Always built.** The pin and the pull are gone, and so is the workflow that published the image. The runner builds `cinderline-default:<hash of the Dockerfile>` when Docker does not have it. A failed build stops the run, and the next poll tries again.
4. **A fixed name for compose files:** `cinderline-default:local` *(assumption: the name)*. Every time the runner builds or checks its default image it points this name at it, and it does so before it uses any project's compose file. Two runners of different versions on one Docker share the name; the last one to build or check wins.
5. **Old images.** The removal at the start still knows the published image pulled by digest, and never removes the fixed name. It first points that name at its own version's image. While that image is not built yet, it leaves the old `cinderline-default:<hash>` images for the next start. A published image with a version tag stays *(assumption)*, as a compose file may still name it. `uninstall` removes them all.

This replaces 2026-11-24-default-image-amd64 and amends points 2 and 4 of [2026-12-22-old-images-removed](2026-12-22-old-images-removed.md).

## Reason

Willem wants to stop using GitHub, keep the source private and give out the runner from a place of his own.

- **1 to 4:** a private Forgejo repository shows its releases only after a login, and every installed runner has GitHub's address compiled in. So the downloads need a public place, and the installed runners one more release from the address they know.
- **5:** without GitHub there are no macOS and Windows machines for the checks. What does not build there still fails on its pull request.
- **6:** the pin had not matched the Dockerfile for weeks and publishing failed, so every machine already built the image, from loose versions. Fixed versions keep what agents run in from changing unseen, without a registry to keep up.
- **7:** a workflow on any branch can read Forgejo's secrets, so a key there that can publish would let a branch an agent wrote put a program on users' machines.
- **The fixed name** replaces the ghcr.io image the README had compose files use. It is not `latest`: Docker Compose pulls that tag again although the image is there. It has no registry in it, and on Docker Hub such a name belongs to Docker's official images, so nobody else can publish one under it.
- **Moving the name before the removal:** during an update the old runner's last turns point the name at the old image again. Removing that image's other tag would keep the image, and it would have no name at all once the fixed name moved on, so nothing would ever remove it.

## Known limits

- Security fixes in PHP, Composer and Node reach the image only when someone moves the versions in the Dockerfile.
- An old image stays on a Docker that two runners of different versions share for as long as a container uses it, as before.
