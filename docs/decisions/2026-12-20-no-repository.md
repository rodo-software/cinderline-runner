# Decision 2026-12-20-no-repository

- **Status:** Accepted
- **Date:** 2026-12-20
- **Source:** Willem, Q3 of the app's feature "MCP jobs: connections, role-led runs and projects without a repository", decided in CL-863; the contract in CL-876 (app decision 2026-12-19-projects-without-a-repository); built in CLR-478 ("runner 5").

## Decision

1. **A repository is optional.** A project may be added without one, for work that belongs to no codebase. Its extra repositories and the projects it links to stay allowed: they have repositories of their own.
2. **How it is marked.** `config.json`'s project entry carries `"no_repository": true`, with `repository` and `forge` empty. It is a choice made at `add` (`cinderline add -no-repository`, or `none` at the repository prompt) or with the page's "No repository" switch, never an empty `repository` alone: an entry whose `repository` is empty without `no_repository` is still refused, as is one with `no_repository` and a `repository` or a `forge`. `internal/manage` holds the rule for the CLI and the page: such a project takes no repository, forge or git token.
3. **What the runner leaves out for it.** No git token is asked, stored or read, and no forge is built: `cinderline forge` and the page's forge form refuse it, and `key list` and the page do not list a git token. Every poll's report says `repository: false` and sends no `forge`; the report of every other project leaves `repository` out, as before. The loop asks for no `held`, `review` or `merge_checks` and takes over no forge Cinderline names, so the tidy, the Review upkeep and the merge check never fetch, push or read pull requests for it. A linked project without a repository gives a run only its extra repositories.
4. **Until runner 6 (CLR-480).** A job offered to such a project, the team's or the Project Manager's, is refused before it is claimed, so the issue is not left In progress: the run does not start, and the next report has a `not_started` error for the issue with code `not_started` and the error "this runner cannot run a project without a repository yet". The slot then waits as after any run that did not start.
5. `status`, the page's project list and the project's page say the project has no repository. `rename` and `remove` work for it as for any project.

## Reason

The runner owns the repository (decision 2026-12-08-runner-owns-repository), so whether a project has one is the runner's fact, which the app learns from its report. An explicit mark keeps a typing mistake, an empty `repository`, from turning a project into one without a repository. The refusal uses the existing `not_started` code with the reason as its `error` value, as the contract's codes are the app's to add; the app shows the reason as it is. Runner 6 replaces it with a run in a folder per ticket.
