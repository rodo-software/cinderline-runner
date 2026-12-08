# Decision 2026-12-08-runner-owns-repository

- **Status:** Accepted
- **Date:** 2026-12-08
- **Source:** Willem, answer 2 on CL-622; the app's record *runner-owns-repository* (2026-12-07), step 2 of its four, built in CLR-392. Step 1, CL-631, made the contract take the report's `forge`; CL-637 and CL-639 stop sending and drop the fields in the app.

## Decision

1. **A forge per project in `config.json`.** A project's entry has an optional `forge`: `github`, `gitlab`, `forgejo` or `bitbucket`. Empty, as before, tells it from the repository's host: github.com, gitlab.com and bitbucket.org are theirs, any other host is Forgejo. `cinderline add` asks for it after the repository (Enter for the one the host gives); `cinderline forge show|set KIND|clear --project KEY` shows, sets and clears it later, and so do the page's Add project form, the Setup's Project step and the project's page. A kind the repository cannot be on (Bitbucket off bitbucket.org) is refused when it is set.
2. **A one-time takeover.** While Cinderline still sends `project.forge`, a project without a forge of its own takes that value into `config.json` at the first poll that names one, and works with it from then on. It never replaces a forge the entry has, also not one set while the loop ran on the old config. A failed save is a Warn; the process keeps the value and the next process takes it over again. So a project on a self-hosted GitLab or GitHub Enterprise keeps working when Cinderline stops sending it.
3. **No comparison of repositories.** The repository pin goes: the runner works on the repository in its own config whatever `project.repository_url` says, also when it is missing or another one, and sends none of the report errors `repository_mismatch` (`no_repository`, `repository_not_https`, `repository_mismatch`). The runner no longer reads `project.repository_url` or `linked_projects[].repository_url`: the fields are gone from its types. A linked project's repository comes from its own entry on this runner, as before. `cinderline add` and the page ask for the repository without offering Cinderline's and refuse nothing because of it. The git token still goes only to the repository typed on this machine.
4. **The runner works with its own forge only.** Every forge call of a run, the Review upkeep and tidying uses the entry's forge (or the one taken over), else the host's; never the one Cinderline sends.
5. **The report's `forge`.** Every poll's `report.forge` is the kind the runner works with for the project: its own setting, else the one told from the host. The first poll of a process, built before its answer, reports the host's when the takeover happens in that answer.

## Reason

The repository was typed twice, on the runner and in Cinderline, and the runner stopped all work when the two differed, so a typo or a moved repository stopped a project until someone found which side was wrong. The runner is what clones, pushes and calls the forge with its own token, so it is the one place the repository and the forge must be right (the app's record). The takeover keeps a project working whose forge only Cinderline knew, without asking anyone to type it again. The app still needs the kind for its prompts and publish notes, so the runner reports it.
