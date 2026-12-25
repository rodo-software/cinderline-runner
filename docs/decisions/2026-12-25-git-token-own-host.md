# Decision 2026-12-25-git-token-own-host

- **Status:** Accepted
- **Date:** 2026-12-24, recorded 2026-12-25
- **Source:** Willem, answer "A: as proposed" on finding 10 of audit CLR-597 (CLR-615).

## Decision

1. **Git gets the token only for the repository's own address**: the same scheme, host and port, compared whole. For any other address the askpass gives nothing and git fails. This holds for the project's repository and for each extra and linked repository, on every fetch, push and check.
2. **The error names the host that asked** and says to change the repository's address if the repository has moved.
3. **A redirect on the same host keeps working.**

## Reason

Git follows a redirect of its first request and asks for the password of the host it ends at. The askpass answered whichever host asked, so a forge, or a proxy in front of it, that redirects to another host gave that host the token. The runner already refused this for GitLab's API (CLR-561).

## Consequence, accepted by Willem

A project or extra repository whose address is an old host name that redirects to a new one stops working: its fetch and push fail until the address is changed.

## How

`tokenFlags` in `internal/workspace` gives the container the expected address as the variable `GIT_TOKEN_HOST`, never as shell text. The askpass reads the asking address from git's question. Case and the default port 443 make no difference.
