# Glossary

The runner's domain terms, as code, issues and decisions use them.

**Code** (of a runner message): what a sentence the runner composes for a person is, such as `push_failed`, sent beside its English text so the app can say it in the reader's language (decision 2026-12-01-runner-text-codes).

**Runner-wide credential**: an API key or a sign-in stored for the runner, used by every project without its own (decision 2026-11-30-runner-wide-credentials).

**Values** (of a runner message): the named parts of its code's sentence, strings and numbers, such as the branch and git's own words of a failed push (decision 2026-12-01-runner-text-codes).

**Setup**: the page's three steps for a new user: Docker, Models, Done, which while there is no project offers two ways to the first one: Add project, or a 24-hour setup code to continue in Cinderline (decisions 2026-11-30-setup-wizard, 2026-12-08-setup-without-project and 2026-12-21-setup-window).

**Setup code**: a secret the runner makes with `cinderline setup-code`, `cls_` and 64 lower-case hex characters, valid 1 or 24 hours, that a person enters in Cinderline under Runners. Not to be confused with the **Setup**, the page's steps for a new user (decision 2026-12-21-setup-window).

**Setup window**: the time from making a setup code until it ends, is closed or Cinderline answers `closed`, during which the daemon asks Cinderline with the code whether an admin there has something for this runner, such as a project to add. The runner has at most one. It has nothing to do with the **Setup**, the wizard (decision 2026-12-21-setup-window).

**Welcome**: the Overview's panel while there is no project, with a button to the Setup (decision 2026-11-30-setup-wizard).

**Auto-update**: the runner installing a new release by itself when nothing runs; on unless `auto_update` is `"off"` (decision 2026-12-05-auto-update).

**Behind**: a runner whose version is lower than the latest release it saw (decision 2026-12-05-auto-update).

**Ahead of stable**: a runner whose Claude Code is a `latest` release it took for a model the `stable` one lacked, until `stable` reaches that version (decision 2026-12-21-claude-ahead-of-stable).

**Failed update** (of an agent CLI): a CLI whose release the runner could not read, or read and could not make live; it keeps its live version while the others go on. Two in a row are reported to Cinderline, for a CLI that is ready (decision 2026-12-22-cli-updates-per-vendor).

**Runner token**: what a runner proves itself with to Cinderline for one project. It belongs to one person in that project, who makes it on the project's Runners page, and the runner that holds it works on that person's issues only; a new one ends that person's old one, never a colleague's (decision 2026-12-24-runner-per-person).

**Moved workspace**: a workspace that is on another Cinderline server now. Its old server refuses the runner token and names the new address, and the runner follows it there after four checks (decision 2026-12-27-follow-moved-workspace).

**Proof** (of a server): the answer that shows that a server has a runner token, without the token being sent: a code calculated from the token, a random value of the runner's and the server's host name (decision 2026-12-27-follow-moved-workspace).

**Runner instance**: one running process of the runner, named by the random id it makes at start (decision 2026-12-05-one-active-runner).

**Active instance**: the runner instance Cinderline serves for a runner token; every other one gets `423` while it is online (decision 2026-12-05-one-active-runner).

**Standing by**: a runner instance refused with `423`, which starts nothing and polls until it takes over (decision 2026-12-05-one-active-runner).

**Leaving poll**: a project's last request on a clean stop or `remove`. It sends only `leaving: true` to free the runner token at once. A terminal hang-up counts as a clean stop unless the runner started with SIGHUP ignored (decisions 2026-12-05-one-active-runner and 2026-12-21-hang-up-is-a-clean-stop).

**Forge** (of a project): the kind of git host its repository is on, `github`, `gitlab`, `forgejo` or `bitbucket`: the entry's own `forge` in `config.json`, else told from the repository's host. Only the runner keeps it, and every poll reports it (decision 2026-12-08-runner-owns-repository).

**Forge takeover**: a project without a forge of its own taking, once, the forge Cinderline still names into `config.json`. It replaced the repository pin, the check that refused work when Cinderline named another repository (decision 2026-12-08-runner-owns-repository).

**Project without a repository**: a project added with `cinderline add -no-repository`, `none` at the repository prompt or the page's "No repository" switch, for work that belongs to no codebase: `"no_repository": true` in `config.json`, with no repository, forge or git token. Its poll reports `repository: false`, the Review upkeep leaves it out, and each of its tickets works in an empty folder of its own at the clone's place, kept as a clone is, with no git or forge (decision 2026-12-20-no-repository).

**Skill bundle**: a library skill's files other than `SKILL.md`, one zip the app makes, which the runner downloads by its SHA-256 (`GET /skill-bundles/{sha256}`), caches for the machine in `skill-bundles/<sha256>.zip` and unpacks into the skill's folder before writing `SKILL.md` (app decision 2026-12-10-skill-files, CLR-419, CLR-420).

**Access** (of a client): how a turn of Claude Code or Codex is paid for: its sign-in (`signin`, a subscription; a Claude `setup-token` token is one) or its API key (`key`). A client holds both at once; a step that names one runs on it, the project's own first, else the runner's, and a step that names none in the runner's own order (decision 2026-12-14-key-and-sign-in-at-once).

**Limit hold**: the runner starts no new run on a Claude or Codex sign-in after a turn hit its 5-hour or weekly limit, until that limit resets, the credential changes or a turn started later finishes. At the weekly limit of one Claude model it holds only that model. It needs no percentage limit (decisions 2026-12-24-limit-hold and 2026-12-24-codex-limit-hold).

**Entry** (of a comparison): one team's ticket in a comparison, which gives one prompt to several teams; its job carries a `start_commit` and its publish is `push_only`, so its branch holds only that team's work and nothing is merged (app decision 2026-12-13-agent-comparisons, decision 2026-12-15-comparison-entries).

**Bare entry**: an entry whose agent gets the ticket as its whole prompt and nothing else of Cinderline: no token, no Cinderline MCP server, no skill packages, no connections. Its `run` steps carry `repository_instructions`, so it still reads the repository's own instruction files (app decision 2026-12-22-bare-entries, decision 2026-12-22-bare-entries).

**Start commit**: the commit an entry's branch starts from and is compared with, the same for every entry of a comparison; the first entry's run reports it as `workspace.start` when the comparison has none (decision 2026-12-15-comparison-entries).

**Judge** (of a comparison): a blind review run of a comparison's entries, in the Project Manager's slot. Its job carries the `start_commit` and the `entries`, each a neutral name (`entry-a`, …) and its real branch; its checkout holds each entry as one neutral commit on the start commit under its neutral name, and nothing else that tells whose work it is (decision 2026-12-15-comparison-entries point 8).

**Entry** (of a lineup): a client, a model and an effort an agent runs on, one of its lineup's first choice and fallbacks. A `run` or `resolve` step names the entry when Cinderline moved the agent to another one during the run; without one the agent runs as the job's team names it (CL-766, CLR-428).

**Server** (of a model provider): one OpenAI-compatible endpoint of a provider, known by its base URL, with its own optional key, `max_agents` and lookahead. A provider's `base_url` is its first server; `more_servers` holds the others (decision 2026-12-16-provider-servers).

**Place** (on a server): room for one run in play: a server has `max_agents + lookahead` of them, and a provider the sum of its servers' free ones, which the poll sends as `provider_places`; a place is in one outstanding poll at a time (app decision 2026-11-25-provider-places, decision 2026-12-16-provider-servers).

**In play**: a run on a provider's server, from its job naming the provider or its first turn on it until it ends, also while it waits for a turn; it keeps that server and takes one of its places (decision 2026-12-16-provider-servers).

**Left out** (of a server): a server whose last model fetch, or the ask before a run, failed: it gets no new run, its places are not counted and its list is not needed for its provider's models, until a fetch answers again (decision 2026-12-16-provider-servers).

**Own server** (of a ticket): the server of the ticket's last run on a provider, kept in its session note per provider while the runner holds a session of the ticket; the ticket's next run goes to it when it is still in the config, not left out and has a free place, else the run moves by the pick and the new server becomes the ticket's own, and it is forgotten when the note names no session any more (decision 2026-12-16-provider-servers).

**Connection**: a remote MCP server of a project: a name, an address (`url` and the `header` its credential goes in) and a fixed credential, a sign-in (decision 2026-12-22-connection-sign-in), or none. The app calls it `McpServer`, the contract `mcp_servers` (decision 2026-12-19-connection-gateway).

**Gateway**: the part of the run's proxy container that forwards an agent's MCP requests to a connection's address and adds its credential, so no agent holds it (decision 2026-12-19-connection-gateway).

**Token channel**: how the gateway gets a sign-in connection's access token from the daemon during a turn: a `docker exec` in the run's proxy container (decision 2026-12-22-connection-sign-in).
