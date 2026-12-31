# Cinderline runner 

The Cinderline runner is a native Go program on a developer's machine that runs agent workflows on a Cinderline instance's issues, each turn in its own Docker container, pushes a branch and opens a pull request.

Status: milestones M0 to M5, M7 (Codex, Gemini CLI, `cinderline login`, client detection, errors reported to Cinderline), M8 (network allowlist) and M9 (the app decides each step) are built. Of M6, the per-project environment (`docker`) is built. See [docs/runner-rewrite-plan.md](docs/runner-rewrite-plan.md).

Cinderline decides, the runner does the mechanics and reports facts (decision 2026-11-16-runner-protocol-v2). The runner sends seven requests: every `poll_after` seconds a poll, with its report (client states, errors) and what it holds, which gets the project's settings, the issue to run when it is idle, the runs to stop, what to do with kept sessions, the Review branches to keep current and, after a restore of Cinderline, the question for the highest ticket number in the repository; at every step of a run `POST /runs/{ref}/next`, which first claims the issue before the run prepares, then reports the step just done (the prepare first) and gets the next one from a closed set (run an agent, resolve a merge conflict, run the project's check command, publish, stop, done); the download of an attachment a step names; the download of a library skill's bundle by its hash (app decision 2026-12-10-skill-files); the upload of the files a `run` step's agent left in `/outbox` to the step's issue (app decision 2026-12-09-runs-attach-files); the setup request, which a runner holding a setup code sends with that code instead of a runner token (decision 2026-12-21-setup-window); and the proof, which it asks without a token of the server a workspace moved to, before it follows it there (see "When your workspace moves to another server"). Which issue runs, which agent works on which issue or sub-issue, the prompts, the budget, every comment and every status move are Cinderline's; the runner keeps the containers, git, the forge, the agent CLIs, sessions and its own safety checks, and writes nothing on an issue but those files.

An agent runs on the client, model and effort the job's workflow names for it, unless a `run` or `resolve` step names an **entry**: when an agent's entry stops (a usage limit, a refused sign-in or key, failed turns), Cinderline moves it to the next entry of its lineup during the run, and the step's turn runs on that entry's client, model and effort, with that client's credential, model provider and allowlist (CL-766). A session belongs to its client: an entry on another client starts a new session, and one on another model of the same client resumes the session on that model, except on Mistral Vibe, which keeps a resumed session's model and so starts a new one.

## Getting started on a Mac

1. Open Terminal, paste the macOS line under "Install" below and press Return. It installs `cinderline`, starts it as a service, and opens its web page in your browser.
2. The page welcomes you. Choose the button to the setup, which has three steps:
   - **Docker:** it shows whether the runner sees Docker, and what to do if not, such as installing Docker Desktop. It turns to ready by itself.
   - **Models:** paste an API key for one of the AI coding tools (Claude Code, Codex, Gemini CLI, OpenCode, Mistral Vibe), or sign in with your Claude, ChatGPT or Google AI subscription (Antigravity CLI, which has no key here) in Terminal as the step explains. One is enough.
   - **Done:** what is set up and what is still missing, and two ways to add your first project.
3. Add your first project, in one of two ways:
   - **Here:** "Add your first project" asks your Cinderline's address, your runner token for the project (made on the project's Runners page in Cinderline, see "Add a project") and a git token (see "The git token" for its permissions).
   - **In Cinderline:** "Continue in Cinderline" asks your Cinderline's address and shows a setup code, valid 24 hours. In Cinderline open Runners, choose "Enter a setup code" and paste it, then create the project there and add it to this runner, typing its repository and git token in Cinderline (see "Add a project from Cinderline"). Close the window in Settings once you are done.

   Either way, check that your repository's CI cannot read secrets from the runner's branches (see "CI secrets").
4. Move an issue of yours to To do in Cinderline: the runner picks it up, works on it, and opens a pull request.

Each step can be skipped and done later: the setup is under Settings, and the sections below hold the details and the commands.

## Supported platforms

`cinderline` is one binary for x86-64 and ARM64. It needs Docker and nothing else on the machine: git runs in a container. Agent containers are Linux on every system; Windows containers are not supported.

| System | Versions | Docker |
|---|---|---|
| macOS | The current and two previous major releases, as Docker Desktop supports them; Apple silicon and Intel | Docker Desktop 4.29 or later |
| Linux | Any distribution that runs a supported Docker Engine; `cinderline service` needs systemd | Docker Engine 26.0 or later, or Docker Desktop 4.29 or later |
| Windows | Windows 10 22H2 (build 19045) or Windows 11 23H2 or later, 64-bit; ARM64 only as far as Docker Desktop's ARM build (early access) runs | Docker Desktop 4.29 or later with the WSL2 backend |

- An older Docker Engine is refused: an agent's container can then be given only its own issue's clone (`volume-subpath`), and older engines also forward DNS lookups from the agents' internal network, a way out past the network allowlist (CVE-2024-29018). Docker Desktop 4.29 ships Engine 26.0.
- On a Windows build below 19045 every command except `cinderline version` stops with an error naming the build it found. Windows Server is not supported: Docker Desktop does not run on it.
- CI runs on Linux only, on Forgejo. There it also compiles and analyses the code for macOS and Windows and builds all six release targets. The tests run on macOS on a developer's own Mac before a release, and no longer on Windows (decision 2026-12-27-off-github).

## Install

Install the latest `cinderline` binary with one line — no sudo or elevation required. Each script downloads the archive for your OS and architecture, verifies its SHA-256 checksum against the release's `checksums.txt` (refusing on mismatch), and installs the binary.

**macOS / Linux:**

```
curl -fsSL https://raw.githubusercontent.com/rodo-software/cinderline-runner/main/scripts/install.sh | sh
```

Installs to `~/.local/bin/cinderline`. If that directory is not on your `PATH`, the script appends `export PATH="$HOME/.local/bin:$PATH"` to your shell's profile (`~/.zshrc` for zsh, `~/.bashrc` for bash or `~/.bash_profile` on macOS, `~/.profile` otherwise), once, and tells you to open a new terminal. For fish and other shells with a different syntax, or with `CINDERLINE_NO_MODIFY_PATH=1` set (`curl … | CINDERLINE_NO_MODIFY_PATH=1 sh`), it leaves the profile alone and prints the line to add yourself.

On macOS the line then installs the user service (see below) and opens the local web page in your browser, signed in: it runs `~/.local/bin/cinderline service install`, waits up to 10 seconds for the runner to answer, and runs `cinderline web`. If the service does not install or the runner does not answer in time, it prints the command to type in a new terminal instead. Running the line again on the same Mac ends the same way. `cinderline update` does neither, and Linux and Windows install only the binary.

**Windows (PowerShell 5.1+):**

```
irm https://raw.githubusercontent.com/rodo-software/cinderline-runner/main/scripts/install.ps1 | iex
```

Installs to `%LocalAppData%\Programs\cinderline\cinderline.exe`. If that directory is not on your user `PATH`, the script adds it there (the user `PATH`, not the machine one) and tells you to open a new terminal. With `$env:CINDERLINE_NO_MODIFY_PATH = '1'` set first, it prints the command to add it instead.

To pin a specific version, set `CINDERLINE_DOWNLOAD_URL` before running (e.g.
`https://github.com/rodo-software/cinderline-runner/releases/download/v0.1.0`).

## Add a project

In Cinderline a project has one runner per person: each person pairs their own, and it works on that person's issues only. Your runner token names you and the project. Make it in Cinderline on the project's Runners page, under "Your runner", with "Pair your runner". An admin can, and so can a member of the project, but not a Viewer; Cinderline asks for your password and shows the token once.

`cinderline add` asks for the Cinderline instance's URL (`https`; plain `http` only on `localhost` or a loopback address, for local development), your runner token for the project, the repository as an HTTPS URL without a user name or password, the forge it is on (`github`, `gitlab`, `forgejo` or `bitbucket`; Enter tells it from the host: github.com, gitlab.com and bitbucket.org are theirs, any other host is Forgejo, so choose `gitlab` or `github` for a server of your own) and a git token. The repository and the forge are kept only on this machine: Cinderline keeps neither, and the runner never compares its repository with one Cinderline names. `cinderline forge show|set KIND|clear --project KEY` shows or changes the forge later. For work that belongs to no codebase, answer `none` at the repository prompt, or run `cinderline add -no-repository`: the project is then added without a repository, and `add` asks for no forge and no git token (the page's "Add project" has the same "No repository" switch). Each of its issues then works in an empty folder of its own, kept for the issue's follow-ups as a clone is and removed with it; nothing in it is committed, pushed or kept, so a result leaves through a connection or as a file in `/outbox`. Such a project cannot use the `docker` environment (its compose file lives in a repository) or comparisons. A project added before this release, without a forge of its own, takes over the one Cinderline still names at its next poll. It checks Docker first (installed, daemon running, Engine 26.0 or later, at least 5 GB free) and stops there if one fails, as `add-repo` does; checks the runner token against the instance as it asks, stores both tokens in the OS keychain (or a 0600 file in the state folder where there is none) and the rest in `config.json`, and reminds you to check that CI cannot read secrets from the runner's branches (see "CI secrets" below). A runner token in use by a runner that is online, on another machine or this one's own running runner, is refused, as by `key set` and the web page: create a new runner token on the project's Runners page in Cinderline to move your runner here (that stops your other runner, not your colleagues'), or stop the other runner and try again after two minutes (about four in a project where nothing happened for a while). When other projects are configured, it offers to copy their model credentials. A running runner picks the project up at once. `cinderline remove [-url URL] [-workspace SLUG] KEY` removes a project, its secrets, its Docker volumes (the clones and the clients' sign-ins) and its paused notes; a running runner drops it at once.

`cinderline key list --project KEY` shows which of a project's secrets are set and where, never their values. `cinderline key set NAME --project KEY` replaces one later, read from stdin (not echoed when typed on a terminal), and `cinderline key delete NAME --project KEY` deletes one. NAME is `runner-token`, `git-token`, `claude`, `opencode`, `codex`, `gemini` or `vibe` for that client's model key, or `connection:NAME` for the credential of a connection Cinderline lists for the project with one; it is bound to the connection's address as Cinderline listed it last, refused while Cinderline lists no such connection, and usually typed in Cinderline instead, which hands it to the runner and keeps no copy. A connection that uses a sign-in shows under the same name: `key list` says whether the runner is signed in, `key delete connection:NAME` removes the sign-in, and `key set` refuses it, because you sign in at the connection in Cinderline. When a sign-in ends, because the other tool withdrew it or its tokens can no longer be renewed, an admin has to sign in again there. Until then an issue in To do that carries the connection shows "Waiting for the runner to serve" with its name. A run that starts anyway goes on without the connection, and its issue gets a "Connections not loaded" comment. In a run already going, the agent's requests to it are refused with "this connection is signed out: an admin has to sign in again", and they work again once someone did. The runner's log says when a sign-in ended, and which run went on without its connection. A new runner token is checked against the instance and must belong to the project; the git token and model keys are stored without a check, as `add` does. Without `--project`, `cinderline key list`, `cinderline key set CLIENT` and `cinderline key delete CLIENT` do the same for the runner's own model keys (see below). A running runner reloads after each change.

A project is its Cinderline URL, its workspace and its key: project keys are unique per workspace, so one account in two workspaces on the same URL can have a project `APP` in each, and both run side by side. `add` stores the workspace the instance names (`default` for a Cinderline without workspaces) and refuses a project that is already added, naming the one it is. Docker volumes, containers, networks and labels are named `cinderline-<workspace>-<KEY>`, or by the key alone in the `default` workspace, so two projects with one key and workspace on different instances would share them: `add` refuses the second, and one written into `config.json` by hand does not run. Commands that take a project key accept `-url` and `-workspace` to choose between projects that share it.

One runner token is for one runner, yours in that project; colleagues' runners have their own tokens and are not affected by anything below. Cinderline serves one runner process per runner token, the active one: another process with the same token (the token typed into `cinderline add` on a second machine, a cloned VM, a copied home folder, a second user of this machine) gets nothing while the active one is online, and stands by. A project standing by starts no run, and `cinderline status`, the web page and the log say so and why: another runner uses your runner token for the project, or this runner's previous process stopped less than two minutes ago (about four in a project where nothing happened for a while). It polls on and takes over by itself once the other has been offline for that long. To move your runner for a project to another machine at once, create a new runner token with "Replace token" on the project's Runners page in Cinderline and give it to `cinderline add` on that machine, or, when the project is already added there, to `cinderline key set runner-token --project KEY`: the new token revokes your old one, so your runner that used it stops.

On a clean stop (Ctrl-C, closing the terminal, `stop`, `stop --drain`, an update or a service manager stop), the runner sends a final poll to free each project's token. `remove` does the same for its project. The next start can take the project at once. After a crash, `kill -9` or a power loss, or if the final poll fails to reach Cinderline, a restart can still stand by for up to two minutes (about four in a project where nothing happened for a while).

Each project entry has an `id`, set at `add` as that same name, which names everything the runner keeps for it on this machine: Docker volumes, keychain entries, the outbox, session notes and run history. A key renamed in Cinderline changes nothing here by itself: the runner keeps working under the old key and `id`. To follow the rename, run `cinderline rename --project OLD`. It asks the instance, with the stored runner token, for the project's key now, and gives the entry that key and the `id` a newly added project would get. The entry's settings stay, and its tokens and keys move to the new name. Docker cannot rename volumes, so the old ones are removed: the clones are fetched again with the next run, kept sessions are gone, and a client signed in with `cinderline login` must sign in again. `rename` refuses while the project runs an issue, has a paused run, or has reports the instance has not received yet, because the volumes may then hold work that is not on the forge. While the runner runs, Cinderline answers only the runner itself: rename the project on the runner's page, or stop the runner first (`cinderline stop --drain`), run `rename` and start it again. An entry that an older runner wrote or renamed keeps the name it had until `rename` is run on it.

### Add a project from Cinderline

A setup code lets an admin of your Cinderline workspace add a project to this runner from the app, typing its runner token, repository and git token there instead of here (decision 2026-12-21-setup-window). Make one on the web page, under Settings, "Set up from Cinderline", on Add project, or, while the runner has no project, at the setup's Done with "Continue in Cinderline" (24 hours there): the Cinderline URL (the first project's is offered; it is checked as `add` checks it) and 1 or 24 hours. Or run `cinderline setup-code 1` or `cinderline setup-code 24`, which asks for the URL. Either shows the code once, with when it ends; the page gives a Copy button and a link to the app's Runners page. In Cinderline open Runners, choose "Enter a setup code" and paste it. Until the code ends, the setup window is open: the runner asks that Cinderline every 30 seconds whether a project is to be added, adds it as `add` does, with the same checks, and serves it at once. It becomes the runner of the admin who entered the code, whoever adds the project, and works on that admin's issues only. Nothing else on the runner changes through it. The page's section and the Overview show the open window, with its end, whether the code was entered yet and for which workspace, and each project added or refused with the reason; `cinderline status` names it too. A new code ends the open window. Close it sooner with "Close now" in that section or with `cinderline setup-code close`. No page or command shows the code again. Choose 1 hour unless you need longer, and close the window once the project is added.

### When your workspace moves to another server

A Cinderline workspace can move to another server, with another address. You do nothing: the runner follows it by itself (decision 2026-12-27-follow-moved-workspace). While the move goes on, the old server answers "come back later" and the runner waits. A run that is busy then finishes its turn, pushes its work and hands its report to the new server. Your tokens, sign-ins, clones and sessions stay, and your projects in other workspaces go on as they were.

Afterwards `cinderline status`, the project on the Overview and its page under Projects show "moved from OLD to NEW" with the time, and the log has a line `workspace moved: the runner follows it to its new server`. In `config.json` the project's `url` is the new address, `moved` says from where, to where and when, and `stored_url` is the address the project was added with. Do not change or remove `stored_url`: the runner finds the project's tokens, session notes and outbox by it.

The old server names the new address, and the runner does not take its word for it. It sends your runner token there only after four checks. When one fails, the project stays at the old address, where it gets no work, and its last error in `cinderline status`, on the Overview and in the log says which check failed and why. The runner tries again after a minute, then less often, up to once an hour. To try at once, restart the runner.

| Check | It fails when | What to do |
|---|---|---|
| 1, the address | the new address is not `https://` and a name under `cinderline.dev`, with nothing after it | Do not go on. Ask whoever runs your Cinderline: the runner follows a workspace to no other domain. |
| 2, DNS | fewer than two of Cloudflare, Google and Quad9 answer, one says that the name does not exist, or they share no public address | A name that is new can take some hours to be known everywhere, so wait first. When the services do not answer, see whether a firewall blocks `cloudflare-dns.com`, `dns.google` and `dns.quad9.net` on port 443. |
| 3, the connection | the new server does not answer at that address, its certificate is not valid, or it redirects | See whether a firewall blocks the new address on port 443. The runner connects directly here, so a machine that reaches the internet only through a proxy cannot pass this check. A wrong certificate is for whoever runs your Cinderline, or comes from something on your network that opens HTTPS traffic. |
| 4, the proof | the server there does not have your runner token | Do not go on. Ask whoever runs your Cinderline whether the workspace is really at that address. |

When a check keeps failing and whoever runs your Cinderline confirms the new address, you can add the project again by hand: `cinderline remove KEY`, then `cinderline add` with the new address. That removes the project's clones, sessions and sign-ins on this machine, so push or save first what is only there.

### The git token

`add` stores the git token without trying it. The first run is the first place a missing permission shows. The runner uses the token in two places. A throwaway git helper container uses it to clone, fetch and push `cinderline/<REF>` branches over HTTPS; pushes are never forced. The runner process uses it to call the forge's API. It never enters an agent container. Git gives it only to the repository's own scheme, host and port (decision 2026-12-25-git-token-own-host): when an old host name redirects to a new one, fetch and push fail and the error names the new host. Then set the project's `repository` in `config.json` to the new address and restart the runner, or, for an extra repository, remove it and add it again. Give it access to this one repository only, with the permissions below. Scope names were checked against each forge's documentation on 2026-11-10, GitHub's again on 2026-12-05, Bitbucket's on 2026-12-27; those marked *(not checked)* could not be confirmed there.

**GitHub and GitHub Enterprise:** a fine-grained personal access token, limited to the repository:

| Permission | Used for | Without it |
|---|---|---|
| Metadata: read (always granted) | finding the default branch when the project names no base branch, and the merge methods the repository allows | no run starts |
| Contents: read and write | clone, fetch, push, and the direct merge (`PUT …/pulls/{number}/merge`), which GitHub lists under Contents | no run starts, its branch is not pushed, or it is not merged directly |
| Pull requests: read and write | opening and finding the pull request, and auto-merge (GraphQL `enablePullRequestAutoMerge`, with the first merge method the repository allows) for trusted workflows, and cancelling it (`disablePullRequestAutoMerge`) *(not checked: GitHub's docs name no permission for these mutations)* | the branch is pushed but no pull request is opened or auto-merged |
| Actions: read | merge status: the GitHub Actions jobs of the pull request's head, which ones run or failed, with their names and links for Cinderline, and the end of a failed job's log. A fine-grained token cannot have "Checks: read", so GitHub refuses it the check runs and the runner reads the jobs instead; check runs of other apps (Vercel, CodeQL, …) are then not seen | the issue's merge status is not updated, and failed CI is not sent back to the agent |
| Commit statuses: read | merge status: the commit statuses external CI sets on the pull request's head | the issue's merge status is not updated |
| Workflows: read and write (optional) | pushing commits that change `.github/workflows/` | GitHub refuses that push |

A classic token needs `repo`, plus `workflow` if agents may change workflows; with it the runner reads the check runs of every app, not only GitHub Actions, and, when none runs or failed, the head's workflow runs too, as one GitHub could not start has no check run. It reaches every repository you can, so prefer the fine-grained one. Auto-merge also needs "Allow auto-merge" turned on in the repository's settings. GitHub auto-merges only into a base branch with protection; without it, and whenever GitHub answers right after the push that the pull request can merge now ("clean status", which may come before CI started), the runner waits 30 seconds after the push, then for the checks itself, and merges directly once none runs or failed. A Review branch the runner updated is then not merged by the runner.

**GitLab (gitlab.com and self-managed):** a project access token, or a personal access token, with the scope `api`. No narrower scope works: `write_repository` covers git but not the API, so it cannot open merge requests. `api` covers both. The role matters too:

- Developer: clone, fetch and push `cinderline/` branches, open merge requests, read their pipeline status and the failed jobs' logs.
- The role the default branch's protection allows to merge, Maintainer by default: auto-merge (squash, remove the source branch once the pipeline succeeds). With a lower role, GitLab refuses the merge request.

**Forgejo and Gitea:** an access token (Settings → Applications) with:

| Scope | Used for | Without it |
|---|---|---|
| `write:repository` | clone, fetch, push, opening and finding pull requests, merge when checks succeed (squash, delete the branch) and cancelling that, merge status and failed checks from the commit status, and the end of a failed Forgejo Actions job's log *(not checked: whether this scope reads the Actions API)*. The log needs the Actions jobs API, which Forgejo 17 has and Forgejo 15 does not; without it the failed check is sent without its log | no run starts, or its pull request is not opened or merged |

Where Forgejo offers tokens limited to chosen repositories, they allow repository and issue scopes, which is enough to run issues.

**Bitbucket Cloud:** a repository access token. It reaches only this repository and belongs to no person, so it keeps working when someone leaves. What follows comes from Atlassian's documentation; nobody has tried it on a real Bitbucket repository yet *(not checked)*.

1. In the repository on bitbucket.org, open Repository settings → Access tokens and create a token with the permissions below.
2. Choose its expiry date with care: once the token expires or is revoked, the project's runs stop until you store a new one with `cinderline key set git-token --project KEY`.
3. Copy the token at once, as Bitbucket shows it only once, and paste it as the git token.

| Permission | Used for | Without it |
|---|---|---|
| Repositories: read and write | clone, fetch and push, finding the default branch when the project names no base branch, and the build statuses of the pull request's head, which give the merge status and the failed checks | no run starts, its branch is not pushed, or the issue's merge status is not updated |
| Pull requests: read and write | opening and finding the pull request, setting its description, and its state for the merge status | the branch is pushed but no pull request is opened, and the issue's merge status is not updated |
| Pipelines: read | the end of the log of a failed Bitbucket Pipelines build's first failed step | a failed check goes back to the agent without its log, with only Bitbucket's words on it |

Who may not make a repository access token can use a user API token with scopes for Bitbucket, made in their Atlassian account *(not checked)*. It needs all five of these scopes, as none includes another: `read:repository:bitbucket`, `write:repository:bitbucket`, `read:pullrequest:bitbucket`, `write:pullrequest:bitbucket` and `read:pipeline:bitbucket`. Within them it reaches every repository its person can, so prefer the repository access token. Project and workspace access tokens also reach more than this repository, and need Bitbucket Premium. App passwords no longer exist.

The runner sends any of these tokens to the API as a Bearer token, and to git as the password of the user `x-token-auth`. It reads no log of a check that another CI reported.

The runner never merges on Bitbucket: its API cannot merge when builds pass, so you merge yourself.

Last, `add` asks for the project's model keys, each optional (press Enter to skip, or to use the runner's key when the runner has one for that client, which the prompt then says): an Anthropic API key or `claude setup-token` token for Claude Code (a `setup-token` token counts as a sign-in, see "Sign a client in instead of storing a key"), an OpenRouter key for OpenCode, an OpenAI API key for Codex, a Gemini API key (or a Vertex AI express-mode key, see `gemini_vertex` below) for Gemini CLI and a Mistral API key for Mistral Vibe; neither of those two has a sign-in here. Prefer a spend-limited API key to a subscription. OpenCode runs with an OpenRouter key, a model provider of the runner (see "Local models"), or both. Like the tokens, keys are typed in plain text and stored in the keychain; none is printed back.

`cinderline key set CLIENT --project KEY` (CLIENT is `claude`, `opencode`, `codex`, `gemini` or `vibe`) sets or replaces one key later, read from stdin, e.g. `cinderline key set opencode --project WEB`, then paste the key and press Enter; `cinderline key delete CLIENT --project KEY` deletes it. Add `-url URL` when projects on several instances share the key. A key leaves the client's sign-in in place: Claude Code and Codex hold both at once, and `key set` says so when the client then has both. `cinderline key list --project KEY` lists a `setup-token` token as a sign-in, and below the keys whether Claude Code, Codex and Antigravity CLI are signed in for the project.

A model key can also be stored once for the whole runner, before any project exists: `cinderline key set CLIENT` without `--project`, e.g. `cinderline key set claude`; `cinderline key list` shows which of the runner's four are set, never their values, and `cinderline key delete CLIENT` deletes one. A turn uses the first of: the project's own key, the project's sign-in, the runner's key, the runner's sign-in (see "Sign a client in instead of storing a key"). So a project's own key or sign-in always wins, and every project without its own then bills the same account, the runner key's. That order is for a step that names no access; a step whose lineup entry names the sign-in or the key runs on that one (see "Sign a client in instead of storing a key"). `cinderline key list` also shows whether the runner is signed in. `cinderline uninstall` removes the runner's keys too.

Then start it with `cinderline run` in the foreground or as a service (below). In the foreground it runs until you press Ctrl-C or close the terminal. Both stop the runner cleanly and interrupt any runs in progress. On macOS and Linux, use `nohup cinderline run &` to keep it running when you close the terminal.

`cinderline run -v` also prints the log on the terminal, one readable line per event, and adds Debug lines (each runner API request) to both the terminal and the log file.

### Extra repositories

A run can read other repositories of the project, read-only. `cinderline add-repo --project KEY` asks for a repository URL (`https://host/path`, without a user name or password), an optional branch or tag (empty for the default branch) and a git token, and checks with `git ls-remote` that the token can read it. The token is given to git as an HTTPS password, so the runner takes HTTPS URLs only, for the project's own repository too; an SSH URL is refused. Each token is stored for its URL alone. `cinderline list-repos --project KEY` lists them and `cinderline remove-repo --project KEY NAME` removes one (NAME is the folder name `list-repos` shows, or the URL).

Before each run the runner fetches them in a git container that alone gets their tokens and mounts them read-only at `/extra/NAME` in the agent's container. Each run has its own copy, removed when the run ends, so runs side by side do not touch each other's. The runner tells Cinderline which it fetched, and Cinderline's prompt lists them. One that fails to fetch is left out, and the runner tells Cinderline, which says so in a progress update. Cinderline knows nothing about them (app decision 2026-11-11-extra-repositories-in-runner).

### Local models

An OpenCode agent can run on a model you host, on any server with an OpenAI-compatible API (llama.cpp, Ollama, LM Studio, vLLM and so on). Add the server to the runner once as a named provider; every project on the runner can then use it, simply by giving an agent in Cinderline the model `<provider>/<model id>`, the id as the server knows it; `openrouter/...` keeps using OpenRouter. The runner gives OpenCode the provider's URL and key for that turn only, and the turn's proxy allows exactly that host and port. A turn whose provider this runner does not have is not started. The runner tells Cinderline the names of its providers, never their URLs or keys, and the model ids each serves: it asks each provider's `GET <URL>/models` (with its key) at start and every 10 minutes, so Cinderline can offer them. A provider that does not answer within 5 seconds is reported without models, and its model is typed by hand.

`cinderline add-provider NAME URL` adds one: NAME is lower-case letters, digits and dashes (not `openrouter`), URL the server's base URL with its port and path, such as `http://studio.local:8080/v1`. It asks for an API key; press Enter when the server needs none. The key is one secret for the whole runner, kept with the other secrets. `cinderline key set provider:NAME` changes it and `cinderline key delete provider:NAME` removes it, both without `--project`. `cinderline list-providers` lists the providers, whether each has a key, which are free and their agent limits, and `cinderline remove-provider NAME` removes one with its key. Providers are in the top-level `providers` list of `config.json`, not in a project.

Cinderline does not know what a provider's models cost, so it shows them as "price unknown". When they cost nothing per token, such as a model on your own machine, add the provider with `--free` (`cinderline add-provider --free NAME URL`): the runner then tells Cinderline it is free, and Cinderline prices its models at $0 in the orchestrator's prompt, the workflow editor and the usage. Without `--free` a provider is not free, which is right for a paid endpoint with a key. `cinderline set-provider NAME --free=true` or `--free=false` changes it later and keeps the key.

A model on your own machine serves only a few requests at once. `--max-agents N` (`cinderline add-provider --max-agents 2 NAME URL`, or later `cinderline set-provider NAME --max-agents 2`) limits the agent turns on the provider at once, over every project on the runner; `--max-agents 0` removes the limit, which is the default. A turn past the limit waits until one on that provider ends, keeping its run's slot and memory meanwhile; the runner logs when a turn starts to wait, and stopping the issue in Cinderline ends the wait. Checks, OpenRouter and the other clients' providers are not limited.

A provider with `--max-agents` also admits runs: at most `max_agents` plus its lookahead runs are in play on it, from when Cinderline starts the run for it, or from the run's first turn on it, until the run ends; a run in play keeps its place between turns, during its checks and its publish. Each poll tells Cinderline how many more runs it may start on each such provider, counted over every project on the runner, and Cinderline leaves an issue in To do while the provider of its first turn has no free place. When a run ends every project polls at once, so the freed place is used without waiting. `--lookahead N` (`cinderline set-provider NAME --lookahead 1`, 0 to 100, only with `--max-agents`) lets that many runs more be in play, each waiting at its turn; 0, the default, starts a run only when a place is free and lets it finish first, which suits a server that keeps one conversation cached: on a llama.cpp server with one slot a conversation pushed out by another run is lost, and reading a long context again can take many minutes. The runner logs when a provider has no free place.

One model may run on several servers, say two llama.cpp servers that each take one job at a time. Add the second to the same provider with `cinderline add-server [--max-agents N] [--lookahead N] NAME URL`, which asks for its own optional key; the provider's first server is the one `add-provider` added. Each server has its own `--max-agents` and `--lookahead`: `cinderline set-server NAME URL --max-agents N` changes them (`set-provider --max-agents` and `--lookahead` change the first server's), `cinderline key set provider:NAME@URL` sets a server's key (`provider:NAME` stays the first server's), and `cinderline remove-server NAME URL` removes a server with its key; removing the first makes the next one the first, and the last one goes only with `remove-provider`. `list-providers` prints a line per server. The Providers page shows and changes the same servers on the provider's card (decision 2026-12-16-provider-card-servers). The servers must serve the model under the same id, so set the name on the server where they differ (llama-server `--alias`, vLLM `--served-model-name`). A run on the provider takes a server when Cinderline starts it for the provider, or at its first turn on it: of the servers with a free place, the one with the fewest runs in play, ties to the first; with none free, the fewest runs of all. The run keeps that server for every turn on the provider until it ends, so the server's prompt cache is used; the runner logs which server a run took and why: its own, picked, or moved (full, left out, gone from the config). The provider's places are the sum of its servers', when every server has `--max-agents`; a server without it leaves the provider unlimited. Cinderline sees one provider and never a server. The runner asks each server's `GET <URL>/models` with that server's own key at start and every 10 minutes, and Cinderline is offered the models every one of the provider's servers that is not left out lists under the same id, so a model a server dropped is not offered; the models' age is the oldest of those lists'. A server that does not answer keeps its last good list, whose age grows, and the runner logs a model that only some of the servers list, naming the servers that lack it, so a naming difference is found without guessing.

A server whose last model fetch failed, or that did not answer the ask below, is **left out** until a fetch answers again: it gets no new run, its places are not counted in the provider's free places, and its list is not needed for the models the provider reports, so one dead server does not empty the provider's models nor start runs that then fail on it. A good fetch brings it back, its places count again and it gets runs. Before a run's first turn on a provider of several servers, the runner asks the server the pick gave it once, the same `GET <URL>/models` with the same five seconds as the fetch, so a server that died since its last good fetch is found at once: one that does not answer is left out and the next server by the pick is asked, and the run takes the first that answers. A provider of one server is not asked before a run, as there is nothing to choose, and behaves exactly as before. The ask runs beside the project's loop, so it delays no poll. When every server of a provider is left out, the provider behaves as one dead provider does today: it reports its last good list with its growing age and its places as counted, and a run takes the server the pick gives and is never refused; its turn fails as today. A run already on a server that then goes down keeps it. The runner logs one line `a server is left out` and one `a server is back`, each with the provider and the server, when a server is left out and when a fetch brings it back; the page and the CLI show nothing about it.

A ticket returns to its own server: the ticket's session note keeps, per provider, the server of its last run, and a next run of the ticket goes to that server when the note still names a session, the server is still in the config, is not left out and has a free place. When the own server is full and another has a free place, the run moves there by the pick, and that server becomes the ticket's own; when the own server is left out or removed from the config, the run picks by the rule. The own server is a cache the runner may lose, kept only in the note: it is forgotten when the note names no session to resume any more (dropped, expired or pruned), so a ticket without a context to resume picks like a new ticket. The model stays `<provider>/<model id>` on every server, so a moved ticket resumes its session and starts no new one.

A server on another machine, say a Mac Studio at `studio.local` running llama.cpp's `llama-server --host 0.0.0.0 --port 8080`:

```sh
cinderline add-provider cerebellum http://studio.local:8080/v1
```

and an agent with the model `cerebellum/qwen3-coder-30b`. The runner's machine must reach that address; the agent reaches it only through the proxy.

A server on the runner's own machine, say Ollama on its default port:

```sh
cinderline add-provider --free ollama http://localhost:11434/v1
```

and an agent with the model `ollama/qwen3-coder:30b`. A URL with `localhost`, `127.0.0.1`, `[::1]` or `host.docker.internal` is reached as `host.docker.internal` on exactly its port: only the run's proxy maps that name to the host, so the agent itself still has no route to the host and no other host port. On Docker Desktop (macOS, Windows) a server listening on `127.0.0.1` works. On Docker Engine on Linux the name maps to the Docker bridge address, so the server must listen on that address or on all addresses (`OLLAMA_HOST=0.0.0.0`, `llama-server --host 0.0.0.0`); one that listens only on `127.0.0.1` is not reachable. An `https` server on the same machine must have a certificate for `host.docker.internal`. A provider is the only way to reach the runner's own machine: a project's `allow_hosts` refuses `localhost`, loopback addresses and `host.docker.internal`.

A model id is only a name to the server, which may answer it with another model, a router or a fallback. `cinderline check-provider NAME MODEL` asks the provider, from the runner's own machine with its key, which model answers: whether its `GET <URL>/models` lists MODEL, then one chat completion of a few tokens without tools, and prints the `model` the answer names, its `system_fingerprint` and `provider` when it has them, and the time it took. It exits 1 when the answer names another id than MODEL, compared exactly, and when the provider is not reachable, refuses the key or does not know the model, each in one line. The key is never printed. A provider with several servers is asked on each, with that server's own key: the output has a block per server, and a server that fails is named with how it failed, which is how a naming difference between the servers shows.

```console
$ cinderline check-provider cerebellum qwen4
Provider:    cerebellum at http://studio.local:8080/v1
Asked for:   qwen4
Listed:      yes
Answered as: qwen3-coder-30b
Took:        1.874s
The answer names qwen3-coder-30b, not qwen4: cerebellum serves another model under that id
```

### Linked projects

A project can link to another one in Cinderline: "A may reach B", one way, never chained (decision 2026-11-11-project-links). Links are managed in Cinderline; the runner only reads them. A run of A can then read and edit B's issues over MCP, and, when B is also added on this runner (same Cinderline URL and key), read all of B's repositories: B's own repository at its base branch and B's extra repositories, mounted read-only at `/linked/KEY/NAME`. They are fetched before every run, resume and follow-up, into a copy of that run's own, each with the token stored for its URL, and Cinderline's prompt lists those the runner fetched. All changes still go into A's own repository; the runner never pushes to B's. When B is not added on this runner, the run goes on without its code and Cinderline says so in a progress update; `cinderline add` it to give runs its code. A repository that fails to fetch is left out and reported, as above.

### Attachments

Files attached to an issue in Cinderline (at most 5, 10 MB in total) reach its run read-only at `/attachments/NAME`. Cinderline names the files each agent turn gets, such as a sub-issue's and its parent's, and its prompt lists them. The runner downloads them with its runner token into the project's folder `attachments/KEY` in its state folder, emptied first, and bind-mounts that folder. It refuses a name that is not one safe file name (a path separator, a character a file system refuses, or one already taken ignoring case) or a file outside the run's issue and its sub-issues: that turn does not start, and Cinderline hears why.

### Sign a client in instead of storing a key

`cinderline login claude --project KEY` or `cinderline login codex --project KEY` runs the CLI's own sign-in (`claude auth login` or `codex login --device-auth`) in a container. Open the link it prints and paste the code back. The credentials stay on that project's state volume of that client, which only that client's runs mount; the runner never reads them. A login keeps a stored Anthropic or OpenAI key, and a later `cinderline key set` keeps the login: the client then has both, and `login` and `key set` say so. A step whose lineup entry in Cinderline names the sign-in (`signin`) or the key (`key`) runs on that one, the project's own first, else the runner's; a step that names neither runs on the first of the project's key, the project's sign-in, the runner's key and the runner's sign-in, as before, so the key wins there. A step that names an access the runner does not have is not started, never run on the other one. A `claude setup-token` token stored as the Claude key is a sign-in, and comes before a Claude login of the same project; it shares the one slot with an API key, so storing one replaces the other. The runner reports each access of Claude Code and Codex with its state (ready, refused, or held back by a limit below), and `cinderline status` shows them per project (decision 2026-12-14-key-and-sign-in-at-once). OpenCode uses the project's OpenRouter key, else the runner's, or the runner's model providers. Gemini CLI has no sign-in: Google no longer serves it on a Google account's sign-in (Code Assist for individuals, Google AI Pro or Ultra), so `cinderline login gemini` is refused; set a Gemini API key or a Vertex AI key with `cinderline key set gemini`. A Gemini sign-in made before is ignored; `docker volume rm cinderline-signin-gemini` removes the runner's.

Claude Code can also be signed in once for the whole runner, before any project exists: `cinderline login claude` without `--project` runs the same sign-in and keeps the credentials on one volume of the runner, `cinderline-signin-claude`, which holds nothing else. A turn uses the first of: the project's own key, the project's own sign-in, the runner's key, the runner's sign-in. So every project without a Claude credential of its own then uses, and bills, that one account. Its sessions stay on its own state volume: only the sign-in is shared, and only a turn that uses it gets it mounted. A successful `cinderline login claude` keeps the runner's Claude key, if it has one, and says so; a step that names neither access then runs on that key, as the order puts the runner's key before the runner's sign-in. A token the CLI refreshes in one project's turn is written to that one volume, so the other projects stay signed in. `cinderline remove` leaves it; `cinderline uninstall` removes it. Settings' Model keys section on the web page shows whether the runner is signed in, and the command to type. To sign in again, for example once the sign-in has expired (the runner never tests it, so the page still says "Signed in"), or to another account, run the same `cinderline login claude` (or `cinderline login claude --project KEY` for a project's own sign-in); it replaces the sign-in on that volume.

Antigravity CLI (`agy`) runs on a Google sign-in only, for a Google subscription (Code Assist for individuals, Google AI Pro or Ultra); it takes no key, and Gemini CLI covers a Gemini API key. `cinderline login agy --project KEY` runs `agy acp --login`: open the link it prints, sign in with your Google account, and paste the code back. `cinderline login agy` without `--project` signs the runner in on `cinderline-signin-agy`, in the same order as Claude Code's, and a turn that uses it gets only the token file mounted, which Antigravity CLI refreshes in place, so the other projects stay signed in. `cinderline pin agy` is refused: Google's release manifests name only the latest release.

Codex can be signed in once for the whole runner the same way: `cinderline login codex` without `--project` runs `codex login --device-auth` and keeps its `auth.json` on `cinderline-signin-codex`, in the same order, keeping the runner's OpenAI key beside it. A turn that uses it links the project's `auth.json` to the runner's, so a token Codex refreshes in one project reaches the others; its sessions, config and history stay on the project's own state volume. `cinderline login codex --project KEY` replaces that link with the project's own sign-in and leaves the runner's as it was. `cinderline remove` leaves it; `cinderline uninstall` removes it.

The daemon reports each client's state (ready, missing the binary, missing a credential, or the provider refused the key) in its runner report, so the Cinderline instance can show what a project is set up for. Logins on the state volume count as configured but are not tested, so an expired login only fails on the first run.

Claude Code subscription limits are reported as `usage_limit` when its result has `api_error: usage_limit_reached` or its last `rate_limit_event` is `rejected`. The reset time, when reported as `resetsAt`, is sent in UTC. The session is kept so a person can continue it after the limit resets; the runner does not wait or retry automatically. Mistral Vibe reports `usage_limit` when Mistral's API refused the turn for billing (HTTP 402, no credit left). Codex, Gemini CLI, OpenCode and Antigravity CLI currently keep reporting `failed`: their supported output formats have no verified subscription-limit signal distinct from ordinary rate limiting. A generic HTTP 429 remains `failed` for every client. Deploy the app's CL-269 support before releasing a runner that sends `usage_limit`.

A turn the provider refused for its sign-in or key is reported as `signed_out` instead, with the client and which credential it used (the runner's or the project's sign-in or key), and no output tail: Claude Code's `authentication_failed` error or a 401/403 API error, Codex's and Antigravity CLI's HTTP 401 or 403. The runner does not retry the turn; the app ends the run and tells the person the command that renews the credential. Deploy the app's CL-739 support before releasing a runner that sends `signed_out`.

## Run as a service

`cinderline service install` registers a user-level service (a launchd LaunchAgent on macOS, a systemd user unit on Linux, a logon scheduled task on Windows) that runs `cinderline run` at login and starts it now; on a machine where it is already installed, it starts it unless it runs. Neither checks Docker: the runner serves its web page even when Docker is not installed or not running, and checks Docker every 10 seconds for as long as it runs. A stopped Docker Desktop, or rootless Docker on Linux, it starts itself, once each time Docker stops; Docker on Linux that needs `sudo`, Colima and OrbStack you start yourself. While Docker is not fine the projects keep polling Cinderline but take no work, and tell Cinderline why; the Overview, under "Needs you", and `cinderline status` say what is wrong, and the projects take work again by themselves once Docker is fine. To keep Docker off, stop the runner. `cinderline status`, `cinderline logs` and `cinderline stop` talk to it; `cinderline service uninstall` stops and removes it. On Linux it needs systemd. `cinderline stop` stops it until the next login. Linux and Windows restart it after a crash; macOS does not, so check `cinderline status` there.

`cinderline uninstall` asks for confirmation (`-yes` skips it), then removes the service, the runner's containers, networks, volumes and images (the default image, also one an older version pulled, the proxy's and those built for a project's agent service), the config and state folders, every project's secrets and the runner's model and provider keys. It lists each project's Cinderline URL and key: revoke that runner token in Cinderline yourself. It leaves the binary and prints its path for you to delete.

## The web page

The runner serves a web page on your own machine (decision 2026-11-26-local-web-page). It shows what the runner does in more detail than Cinderline does, and it changes the runner's local config. The page has these parts:

- **Overview:** the runner, its memory budget, each project's connection to Cinderline and the runs in flight. Under "Needs you" it shows what is wrong with Docker, while no project can run, each project's last error, and an open setup window with its end. While the runner has no project, it opens with a welcome and a button to the Setup.
- **Setup:** three steps for a new user, one at a time, with Back and Continue: **Docker**, which shows Docker's state as the runner sees it (not installed, not running, too old, too little disk, or ready) with what to do, and changes by itself once Docker is ready; **Models**, a card per client (Claude Code, Codex, Gemini CLI, OpenCode, Mistral Vibe, Antigravity CLI) that says "Key set", "Signed in" or "Not set up", with a field to paste the runner's API key for it (stored as `key set` stores it, unchecked, and never shown again; Antigravity CLI takes none) and, for the three that can sign in, the steps to sign in to a subscription in Terminal with `cinderline login CLIENT` and a Copy button; it turns to "Signed in" by itself, asking every few seconds while the step is shown. It says these are used and billed by every project on the runner, links to Providers for a model on your own machine, and lets you continue with nothing set up, saying an agent cannot run until one client is; and **Done**, what is set up and what is still missing, with where to do it, and what happens next; while the runner has no project, it ends with two ways side by side: "Add your first project", to Projects' Add project, which has a hint for a new user under each field and the reminder about CI secrets, and "Continue in Cinderline", which makes a 24-hour setup code (see "Add a project from Cinderline"). With a project it ends with "Go to the Overview". The setup adds no project itself. Any step can be skipped. The setup stores nothing: opening it again shows the runner's real state. Settings links to it.
- **Runs:** the runs in flight and the finished ones, each from the moment its job is taken. Each run opens its own page with its steps in order (`prepare`, `run`, `resolve`, `check`, `publish`, `stop`), each with its agent, client and model, the model that served the turn where the client's output names one that differs ("served by …"), its outcome, the hosts the egress proxy refused, or opened under the log-only host policy, and a link to the issue in Cinderline. An agent turn shows the prompt Cinderline sent (folded), then a live timeline of the agent's text and tool calls with their results, tokens and cost where the client reports them. Claude Code's and Codex's output is parsed into that timeline; another client's lines are shown as raw lines. Lines the parser does not know, such as the client's start and status lines, are hidden until you turn off the switch "Hide system messages". A second switch shows the raw lines of any turn. The `prepare` step shows live what the run's preparation does (fetching, the clone and its start commit, merging the base, the compose image's build output or pull). The runner claims the issue in Cinderline before it prepares, so the issue is In progress from the job taken; a preparation that drops the job, for too little memory or a diverged branch without a person's choice, gives it back to To do and ends the run as not started with the reason, and an error ends it as failed and Cinderline blocks the issue with it. Output keeps its colours, as a terminal shows them, and a filter above each step shows only the lines that hold its text, also after the run. While the page shows a run in flight, it also shows the live CPU and memory of the agent's container and of each compose service.
- **Projects:** one page per project, with its repository and the forge it is on (its own, set or cleared there, else the one its host gives), its other repositories, hosts, skill packages, memory, parallel runs, transcript days and secrets (for a connection with a sign-in: whether it is signed in, and Delete), and forms to add a project, rename one or remove one.
- **Providers:** the model providers (see "Local models"), one card each with its name, Free and Remove, one block per server with its base URL, its limits and its API key (whether it is set, never the key), Remove for a server while the provider has another (its only server goes with the provider's Remove), and an Add server line; a button opens the form to add a provider. Every change stores what the CLI's stores and reloads the runner.
- **Settings:** a menu of sections at the left, the most often changed first. **Hosts and skills:** the hosts and skill packages for all projects and the host policy (log only asks you to confirm). **Runs:** parallel runs, the Claude subscription limits with what each sign-in's last Claude turn saw of its windows, the Codex subscription limits with what was last read of each ChatGPT sign-in's windows, and transcripts. **Runner:** the version, and buttons to update the runner, stop it, stop it once its runs have finished, and replace its CA. **Model keys:** the runner's own key for each client (Claude Code, OpenCode, Codex, Gemini CLI, Mistral Vibe), which every project without a key or sign-in of its own uses and bills: whether each is set, a field to set or replace it, and Delete; a value is never shown. Under it, whether the runner is signed in to Claude Code, Codex and Antigravity CLI ("Signed in"), and the command that signs it in, or in again, `cinderline login claude`, `cinderline login codex` or `cinderline login agy`, to type in a terminal. A project's page says, where its key for a client is not set, that the runner's is used when there is one. **Web page:** its port, and turning it off. **Set up from Cinderline:** making a setup code, the setup window it opened, what came through it, and "Close now" (see "Add a project from Cinderline"). **Advanced:** what is set only in config.json, and the commands that need a terminal.
- **Log:** the runner's log, followed as it grows.

The page can do everything the `cinderline` commands can, except `login`, `uninstall`, `service` and `run`, which need a terminal, and `pin` and `debug-mcp`. For the first four it shows the command to type. It never stops, retries or skips a single run: that is Cinderline's decision. Removing or renaming a project asks you to type its key. Update, stop and replacing the CA ask you to confirm.

The page is served by the running runner itself, so there is no page while it is stopped. It is on by default; `cinderline web off` turns it off:

- `cinderline web on` turns it on and `cinderline web off` turns it off, and a running runner takes the change at once.
- `cinderline web port N` moves it to port N (1024 to 65535, default 7420).
- `cinderline add` and `cinderline status` end with a line giving its address, or saying it is off.
- `cinderline web` prints the page's address with its token, `http://127.0.0.1:7420/?token=…`, and opens it in your browser, through a private file so that other users of the machine do not see the token. A browser that may not read that file, such as a Snap or Flatpak one on Linux, does not open the page by itself: after 15 seconds the command says so, and you open the printed address yourself. `cinderline web --no-open` only prints it. While the runner does not serve the page, it does neither and says why.
- The token signs your browser in. After that, the browser uses a cookie that lasts until you close it; then run `cinderline web` again. Treat the URL with the token like a password.
- `cinderline web --new-token` replaces the token, after which every open page must be opened again with `cinderline web`.

If the port is taken when the runner starts, the log says so once and the runner goes on without the page. A page that is to move to a taken port stays where it is: Settings refuses the port, and after `cinderline web port N` the log says so. The runner tries the port again at every change to its config, and at `cinderline web on`. While the page is not served, `cinderline web` fails and names the port, so the program that holds it never gets the token.

The page listens on `127.0.0.1` only, so it can be reached only from the machine the runner runs on. There is no setting to open it to the network. To use it from another computer, forward the port over SSH. On that computer, run this, where `host` is the machine the runner runs on:

```
ssh -L 7420:127.0.0.1:7420 host
```

Then run `cinderline web --no-open` on `host`, in that SSH session, and open the URL it prints in the other computer's browser. The token is still needed. Keep the same port on both ends: the page answers only to `127.0.0.1:<its port>` and `localhost:<its port>`, so a forward to another local port is refused. How the page is protected is in [docs/security.md](docs/security.md).

The page shows a run after it has ended, and after a restart, from its transcript: the runner keeps each run on disk under `transcripts/` in the state folder (see "Configuration"), redacted like the log. Old runs are removed at start and every hour:

- `cinderline transcripts` shows how long runs are kept and how much disk they may take, runner-wide and per project.
- `cinderline transcripts DAYS` sets how many days runs are kept, 0 to 365, 14 by default. With `--project KEY` it sets that project's own number, which wins.
- `cinderline transcripts clear` goes back to the default (or, with `--project KEY`, to the runner-wide number).
- `cinderline transcripts --max-size SIZE` sets the most disk all transcripts take together, such as `512m` or `2g`, at least `100m`, 1 GB by default. Over that, the oldest runs are removed first.
- With 0 days a run is kept only while it runs: you can follow it live, but it is removed when it ends and cannot be opened afterwards.

The agent's output, and the check command's, is in the page and no longer in the runner's log: `cinderline logs` and `cinderline run -v` show the runner's own events, not what the agent prints.


## The debug MCP server

To find out where the time of a ticket went, a model such as Claude Code can ask the runner itself (decision 2026-12-04-debug-mcp). The runner serves an MCP server with four tools that only read:

- `list_issues`: the issues it ran last (10 unless you ask for more, at most 50), each with its runs and where each run's time went: the prepare before the first step, each kind of step, the time between steps, and the time between runs, when the issue waited for a person, the queue or a review.
- `get_run`: one run's steps with their agent, client, model, the model the turn's output named (`served_model`), start, end and outcome, and the runner's own split of each step: setup, the wait for a model provider, the wait for CI and the merge, the time inside the agent's tool calls and the slowest of those calls.
- `get_step`: what happened inside one step, each event with the time it took: a tool call until its result, a check's line until the next one. `min_seconds` leaves only the slow ones.
- `get_log`: the runner's log lines in a window of time, for what happens outside a step.

Turn it on by asking for its token:

```
cinderline debug-mcp
```

That prints one command, `claude mcp add --transport http cinderline-debug http://127.0.0.1:7420/mcp --header "Authorization: Bearer …"`. Run it, then ask Claude Code where the time of your last tickets went. Until `debug-mcp` has made the token, the server refuses every request. `cinderline debug-mcp --new-token` replaces the token, after which the server must be added again.

The server is part of the web page's listener: `127.0.0.1` only, on the page's port, and off while the page is off. It reads the same transcripts and log the page shows, redacted, so it knows the runs the transcripts still hold (see `cinderline transcripts`). The token opens nothing else: not the page, its config or its secrets. Treat it like a password all the same, since the transcripts hold prompts and everything the agents printed. A step's split and a run's prepare time are kept from the release with this server on; older runs show their steps' times without them.

## Configuration

`config.json` lives in the `cinderline` folder of the OS's user config folder (`~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%` on Windows), with the log and other state in its `state` subfolder. It holds no secrets. Besides what `add` writes, you can set:

- `keep_sessions_for`: how long a finished run's agent session and worktree are kept after its last run, so that moving the issue back to To do continues the same session with its full context; in a workflow's line that is the session of every agent that had a turn on the issue, so each continues its own, on its own client; days such as `"7d"` or hours such as `"36h"`, `"7d"` by default, `"off"` for no age limit. Sessions of Done, Cancelled or archived issues are always deleted.
- `min_free_disk`: when free space on Docker's disk (where the worktree and session volumes are) is below this, kept sessions are deleted oldest first; such as `"10GB"`, in `MB`, `GB` or `TB`, `"10GB"` by default, `"off"` to never delete them for space. The runner applies both limits, per project, to the sessions Cinderline says it may expire (those of issues no run needs now), at start, after each run and every ten minutes, leaving out the issues being worked on; a worktree with unpushed commits is never deleted. A follow-up whose session was deleted starts fresh, and Cinderline says so on the issue.
- `providers`: the runner's model providers for OpenCode, for every project, which `add-provider` writes, each with its optional `free`, `max_agents` and `lookahead`; its `base_url`, `max_agents` and `lookahead` are its first server, and `more_servers`, which `add-server` writes, lists its other servers, each `{"base_url": ..., "max_agents": ..., "lookahead": ...}` (see "Local models").
- `host_policy`: what every project's agents may reach besides the allowlists, `log`, `consent` or `strict`, which `cinderline host-policy log|consent|strict` sets (see "Network"); `consent` when absent. A project and a provider may have their own `host_policy`, which `host-policy POLICY --project KEY` and `--provider NAME` write; a step takes the strictest one set. An older runner's `strict_hosts: true` is read as `strict` and written as `host_policy` the next time the file is written.
- `allow_hosts`: extra `host:port` entries every current and future project's agents may reach (see "Network"), which `allow-host` without `--project` writes, never `localhost`, a loopback address or `host.docker.internal`.
- `allow_skills`: skill packages, `{"name": ..., "url": ...}`, that every current and future project's runs may load under the `strict` host policy (see "Network"), which `allow-skill` without `--project` writes.
- `claude_five_hour_limit` and `claude_week_limit`: the percent, 1 to 100, of a Claude subscription's 5-hour or weekly window at which the runner starts no new run with a Claude agent; unset, the default, is no limit. `cinderline claude-limits 5h|week N|off` sets them and `cinderline claude-limits` shows them; a running runner takes a change at once. The runner learns the windows from its own Claude turns, per sign-in (the runner's or a project's own), and keeps the last seen in `claude-windows.json` in its state folder, forgetting a sign-in's when `login claude` or `key set|delete claude` changes it; a window past its reset counts as 0, and an API key is never held back. A limit holds back the sign-in only: with a key beside it, the report has the sign-in held and the key ready, and Cinderline runs a lineup entry on the key. While a project's sign-in is at a limit and its Claude Code runs on it, Cinderline offers none of its issues with a Claude agent that can run only there and runs the others; runs already going carry on. A Claude Code that no longer reports the windows is not held at a percentage and logs one warning. Needs a Cinderline with the `usage_held` client state. Also without these settings, a run that hits the 5-hour or weekly limit itself holds its sign-in back the same way until that limit resets, the sign-in changes or a later turn on it finishes; `cinderline claude-limits` and Settings → Runs show until when. A run that hits the weekly limit of one model holds back only that model, and only a later turn on that model ends it early; this needs a Cinderline that knows `held_models` (CL-1179), deployed before the runner is updated.
- `codex_five_hour_limit` and `codex_week_limit`: the same for Codex on a ChatGPT sign-in and runs with a Codex agent, set with `cinderline codex-limits 5h|week N|off`. The runner reads the windows from Codex itself: the container that lists Codex's models every 10 minutes also asks its `app-server` for `account/rateLimits/read`. That is no turn and uses no usage, and Codex makes the call with its own sign-in. It keeps the last seen in `codex-windows.json`, forgotten when `login codex` or `key set|delete codex` changes the sign-in. An API key is never asked or held back, and a sign-in beside a key is still read, so its limit holds back the sign-in only; an answer the runner cannot read holds nothing back and logs one warning. After a failed Codex run on a sign-in the runner reads the windows once more: a full one means the run hit the limit, which holds the sign-in back until it resets, as for Claude and also without these settings.
- `max_parallel_runs`: the most workflow runs of each project at once, 1 to 10, `1` by default, unless a project sets its own (below). `cinderline parallel set N` sets it, `cinderline parallel clear` returns to `1`, and `cinderline parallel show` shows it with each project's value and whether that project overrides it; add `--project KEY` to set, clear or show that project's own value instead. A project takes a change once its runs in flight have finished.
- `transcript_days`: how many days each run is kept on disk for the local web page, 0 to 365, `14` by default; `0` keeps a run only while it runs. `cinderline transcripts DAYS` sets it, `cinderline transcripts clear` returns to `14`, and `cinderline transcripts` shows it with `transcript_max_size` and each project's own value; add `--project KEY` to set, clear or show that project's own value, which wins, instead.
- `transcript_max_size`: the most disk all kept runs take, runner-wide only, written like `memory` (`m` or `g`, 1024-based), at least `100m`, `1g` by default, which `cinderline transcripts --max-size SIZE` sets.
- `web`: `"on"` or `"off"`, whether the runner serves its web page (see "The web page"), on when absent, which `cinderline web on|off` sets; `web_port`: its port on `127.0.0.1`, 1024 to 65535, `7420` by default, which `cinderline web port N` sets. A provider on the runner's own machine may not use that port.
- `auto_update`: `"off"` keeps the runner from installing a new release by itself; on when absent, the default. `cinderline auto-update on|off` sets it (on removes the field) and `cinderline auto-update` shows it; Settings → Runner has the switch. See "Update" below.
- Per project: `allow_hosts`, extra `host:port` entries that project's agents may reach (see "Network"), which `allow-host --project KEY` writes, never `localhost`, a loopback address or `host.docker.internal`; `allow_skills`, the skill packages that project's runs may load under the `strict` host policy, which `allow-skill --project KEY` writes; `forge`, the forge its repository is on, `github`, `gitlab`, `forgejo` or `bitbucket`, which `add` and `forge set|clear --project KEY` write (unset, it is told from the repository's host; see "Add a project"); `memory`, the memory limit of its agent containers (see "Environments"), which `memory set|clear --project KEY` writes; `max_parallel_runs`, the most of its workflow runs at once, 1 to 10, which overrides the runner-wide `max_parallel_runs` and which `parallel set|clear --project KEY` writes: with more than 1, Cinderline offers the first To do issues up to the free slots and the project's own cap on parallel runs set in Cinderline, and each runs in its own slot, worktree and branch, each slot taking its own share of the memory budget, while the Project Manager's conversations run in slots of their own next to them, as many at once as the project's setting in Cinderline and the memory budget allow (needs a Cinderline with parallel runs; an older one still gets one run at a time); `transcript_days`, its own, which `transcripts --project KEY DAYS|clear` writes; `openai_base_url`, an OpenAI-compatible base URL for Codex; `gemini_vertex`, `true` when the Gemini key is a Vertex AI express-mode key; `extra_repositories`, which `add-repo` writes (see "Extra repositories").

Unknown fields are refused, except those an older runner wrote (`names_by_key`, `allow_existing`, `merge_poll_seconds`, `build_image`): they are ignored with a warning and left out the next time the file is written. `add`, `rename`, `key set`, `key delete` (also of a provider's key), `login`, `add-repo`, `remove-repo`, `allow-host add|remove`, `allow-skill add|remove`, `forge set|clear`, `memory set|clear`, `parallel set|clear`, `claude-limits` and `codex-limits` when they change a value, `transcripts` when it changes a value, `web on|off|port N`, `add-provider`, `set-provider`, `remove-provider`, `add-server`, `set-server`, `remove-server`, `host-policy` when it sets or clears a policy, and `auto-update on|off` make a running runner reload the file; `remove` reloads it too. A reload cuts no run: each project takes the change once its own runs have finished, taking no new work meanwhile, and the command returns at once, naming the issues that still run on the old config; `cinderline status` shows those projects until they have. Only `remove` and `rename` wait, for their own project's runs, before they remove its Docker volumes; `remove` deletes the project's secrets then too, as its runs still use them. Press `s` while they wait, and confirm with `y`, to stop the runner at once instead, after which the service starts again: at the next poll Cinderline moves the issues of the runs it cut to Blocked with a note naming the branch, and a person moves them back to To do to run them again. Ctrl-C ends the wait and keeps the project's volumes and secrets, and a runner that refuses the reload, for example while it drains, keeps them too; the command then says how to find them. After a hand edit, restart the runner.

## Network

Each issue runs on its own internal Docker network with an egress proxy, its only way out (decision 2026-11-09-network-allowlist). The proxy allows exact `host:port` pairs, no wildcards:

- the model provider of the run's client only (`api.anthropic.com`, `openrouter.ai`, `api.openai.com` or the `openai_base_url` host, `generativelanguage.googleapis.com` or `aiplatform.googleapis.com`, `daily-cloudcode-pa.googleapis.com` and `oauth2.googleapis.com` for Antigravity CLI, or for OpenCode the host and port of the runner's provider the agent's model names), plus that provider's sign-in hosts when the run uses a sign-in;
- the project's Cinderline host, for MCP;
- the package registries: `repo.packagist.org`, `packagist.org`, `codeload.github.com`, `api.github.com`, `registry.npmjs.org`, `proxy.golang.org`, `sum.golang.org`, on port 443;
- the runner's and project's `allow_hosts`, which refuse `localhost`, loopback addresses and `host.docker.internal`;
- the hosts a person allowed for the issue in Cinderline, unless the host policy is `strict` (below).

No forge (git fetch and push run in a separate helper container), and `host.docker.internal` only on the port of a provider on the runner's own machine, for a turn that uses it (see "Local models"). The run's log names each refused host and why, and the runner report counts them.

After each turn and each check, the runner tells Cinderline which hosts the proxy refused during it (decision 2026-11-17-hosts-from-cinderline), up to 20, each with why: on no allowlist, allowed in Cinderline but a private address, allowed in Cinderline but the host policy is `strict`, or the runner's own machine. Where the proxy could read it, it adds the first request's method and URL, without its query, fragment or user info (see "The runner's CA"); never its headers or body. Cinderline names them on the issue and asks a person whether to open them: *Yes, this run* opens a host for that issue's next runs only, checked as an `allow_hosts` entry is, so never the runner's own machine. To open a host for every run, add it to the project's `allow_hosts` in `config.json` with `cinderline allow-host add HOST:PORT --project KEY`, or omit `--project KEY` (with an extra confirmation prompt) to allow it for all current and future projects; nothing in Cinderline does that. `cinderline allow-host list [--project KEY]` lists the entries and `cinderline allow-host remove HOST:PORT [--project KEY]` removes one. The change applies to every run started after the command, not to one already going.

The host policy sets what agents may reach besides the allowlists above (CLR-341). It is set on three levels (CLR-446):

- the runner, for every project: `cinderline host-policy POLICY` (Settings → Hosts and skills sets it too);
- a project: `cinderline host-policy POLICY --project KEY`;
- a model provider (see "Local models"), for the turns of agents whose model is on it: `cinderline host-policy POLICY --provider NAME`, say for a self-hosted model that must never reach the internet.

A step takes the strictest policy set on its levels, in the order `log`, `consent`, `strict`: a stricter level is never loosened by a looser one on another. A level without its own policy does not count, and with none set the step is on `consent`. A runner-wide `consent` that a person sets is stored as `consent` and counts as that level, so a project's or provider's `log` does not loosen it; the listing and Settings tell a `consent` that is set from the one that is only the default. `cinderline host-policy clear --project KEY` or `--provider NAME` removes that level's own policy; `clear` without either removes the runner's own policy, and a runner that made no choice still lets a project choose `log`. The provider's level applies to the turns of an agent on it; a check takes the runner's and the project's, and a run's catalog skill packages are refused under `strict` when any agent of its workflow is on a strict provider. `cinderline host-policy` lists the runner's policy and every project and provider that sets its own. Each step's transcript names its policy and where it came from, such as `strict (project SBAH)`, and every poll tells Cinderline the project's, the strictest of the runner's and the project's; a host Cinderline allowed that a strict provider's turn ignored is reported as refused under `strict`. The `allow_hosts` of each level keep opening their hosts under `strict`.

- `consent`, the default: as above, a person opens a refused host for one issue's runs in Cinderline.
- `strict` (`cinderline host-policy strict`): the runner ignores every host Cinderline allows and tells Cinderline so, which then does not ask: the agent goes on without the host.
- `log` (`cinderline host-policy log`): agents reach any host at a public address. The runner's own machine and private, loopback and link-local addresses stay refused. The run's log and its page name each host on no allowlist that the proxy let through, up to 20 per step, by host and port only: the proxy does not read that traffic. After each turn and each check the runner also tells Cinderline those hosts, which names the new ones on the issue without asking anyone, and every poll tells Cinderline the host policy, whose Runners pages then warn that the runner has no egress boundary. This removes the egress boundary: an agent misled by text it read can send its model key, its scoped Cinderline token and the code to any host. Use it only on projects whose issues, comments and repositories you trust.

### The runner's CA

The runner makes its own certificate authority on its first start (app decision 2026-11-25-blocked-host-urls), so that Cinderline can show the URL an agent tried on a host the proxy refused, not only the host. The egress proxy uses it to sign a certificate for a host it is refusing anyway, reads the first request, answers it with `403` and closes. It never signs one for an allowed host, whose traffic it passes on untouched, nor for the runner's own machine (`localhost`, loopback addresses, `host.docker.internal`), which it refuses with `403`. The handshake and the request's head must arrive within 5 seconds and 64 KB; the body is never read. A client that pins certificates, ignores the CA or only speaks HTTP/2 fails the handshake, and Cinderline then shows only the host.

- **Where it lives.** The key and certificate are in `ca/ca.key` in the state folder, readable by your user only (`0600`). The certificate alone is in `ca/ca-<hash>.crt`. The key never leaves the machine: it is not sent to Cinderline, not logged and not mounted into any container. Each turn's and check's proxy gets a new intermediate CA of its own, valid for 48 hours, with its key in the proxy container's environment.
- **What a container gets.** Every agent and check container gets only the certificate, read-only, at `/etc/cinderline/ca.crt`, and `NODE_EXTRA_CA_CERTS` points at it. Before the container's command starts, a short script joins the image's own roots (`/etc/ssl/certs/ca-certificates.crt` or its equivalent, or the image's `SSL_CERT_FILE`) and the CA into `/tmp/cinderline-ca-bundle.pem`. It points `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and `GIT_SSL_CAINFO` at that bundle, so the public roots keep working. An image without a bundle at a known place keeps its own roots, and only Node trusts the CA there. Tools that pin certificates or bring their own roots do not trust it, and Cinderline then shows only the host.
- **Rotation.** The CA is valid for 5 years and replaced 30 days before it ends. `cinderline rotate-ca` replaces it now. A new CA reaches only the containers started after it; the running ones keep the old certificate, whose file stays.

### Skill packages

An issue in Cinderline can carry skill packages: public git repositories, each pinned by the commit Cinderline resolved (app decision 2026-11-26-skill-packages). The runner checks each one, fetches it at that commit on its own network, outside the agents' proxy and without a token, and refuses any other commit. Each package is kept in one read-only Docker volume per repository and commit, which every project shares; a volume no run has used for 30 days is removed. The runner tells Cinderline per package whether it loaded it.

Every turn of the issue's run, the orchestrator's, the workers' and the Merge Resolver's, sees each loaded package that Cinderline gives its agent (all of them, unless an admin chose otherwise for that agent) read-only at `/skills/<name>`, and each agent CLI loads it as fully as its pinned version can without an install step or network (decision 2026-11-26-skill-package-mounts): Claude Code as a plugin (`--plugin-dir`), with its skills, subagents and hooks, but never its own MCP servers; Gemini CLI as an extension when the package has a `gemini-extension.json`, else its skills; OpenCode its skills and its `.opencode/plugins` files; Codex, Mistral Vibe and Antigravity CLI their skills only. A package's hooks and scripts run in the agent's container, behind the same proxy and with nothing added to the allowlist, and need their interpreter (such as `node`) in the project's image. What a package can reach is in [docs/security.md](docs/security.md).

Under the `strict` host policy, the runner loads only the packages you allow by name and repository URL, exactly as Cinderline's catalog has it: `cinderline allow-skill add NAME URL --project KEY`, or without `--project` (with an extra confirmation prompt) for all current and future projects. A package whose catalog entry later points to another URL is refused again. Built-in packages, such as ponytail, load under every policy without `allow-skill`: the runner downloads their files from Cinderline itself and never from their repository. `cinderline allow-skill list [--project KEY]` lists the entries and `cinderline allow-skill remove NAME [--project KEY]` removes one.

### Library skills

An issue can also carry library skills: skills people wrote in Cinderline's library (app decision 2026-12-01-library-skills). Each comes in the job as its `SKILL.md` text, and the runner writes it in a folder of the run that every turn sees read-only at `/library_skills/skills/<name>`; the folder is removed when the run ends. A library skill may also bring files (`scripts/`, `references/`, images): a skill bundle, one zip of at most 8 MiB that unpacks to at most 300 entries, each file at most 5 MiB and 25 MiB in all. The runner downloads it from Cinderline's API by its SHA-256, checks its size and hash, and keeps it in `skill-bundles/<sha256>.zip` in the state folder, one cache for every project, so the next run with the same bundle downloads nothing; a bundle no run has used for 30 days is removed. Each run unpacks it into the skill's folder before writing `SKILL.md`. A bundle that cannot be downloaded or unpacked fails the whole skill, and the run goes on without it.

The skill's folder is read-only, so a script must not write beside itself, only elsewhere, such as in the clone. What a script needs, such as `python`, `node` or its packages, must be in the project's image; the runner installs nothing for it. Under the `strict` host policy, library skills and their bundles load without `cinderline allow-skill`, which stays for packages only: the runner itself fetches the bundle from Cinderline, as it fetches attachments, and no container fetches anything. What a skill's files can reach is in [docs/security.md](docs/security.md).

## Environments

A project runs in the default environment unless an admin sets its environment to `docker` in Cinderline: the default image (PHP 8.4 with gd and no command-line `memory_limit`, Composer, Node 22, git, procps, a headless Chromium at `/usr/bin/chromium` that Puppeteer and Playwright use instead of downloading one) on the network above, with no other service and no database. With `docker`, each turn runs in the project's own compose file, read from the base branch only (`.cinderline/compose.yml` by default, path and agent service set in Cinderline), so a pull request cannot change what runs for its own issue. The agent runs in the agent service's image (`agent` by default), pulled or built, with that service's environment, hardened as in the default environment; the other services start beside it with `docker compose up --wait` on the run's internal network, behind the same egress proxy, and every container is removed after the turn. The services' named volumes stay for the issue's next turns, its check and its follow-ups, also across a restart of the runner, and are removed with the issue's clone; a service that keeps its state elsewhere starts empty every turn. The agent service's own command, entrypoint, user and mounts are not used. This needs `docker compose`; it runs with only the variables the docker CLI needs, so the file cannot read the runner's environment.

Each agent turn and each check runs in a container limited to 4 GiB of memory, without swap, so a turn that needs more is killed rather than taking memory from other runs or the machine. `cinderline memory set 8g --project KEY` sets another limit for one project (`m` or `g`, 1024-based as in `docker run --memory`, at least `256m`), `cinderline memory show --project KEY` shows it and `cinderline memory clear --project KEY` returns to the default. A `mem_limit` on the agent service of a project's compose file wins over both. The other services of the file keep their own `mem_limit`, or none. The egress proxy is limited to 64 MiB.

Runs start only while their memory fits. The runner shares one budget among the runs of all its projects: Docker's total memory (`docker info`: the VM's size on Docker Desktop, the machine's on Linux) less 1 GiB for the proxies, the git helpers and Docker itself. A run counts its agent container's limit plus each other service of the compose file: its `mem_limit`, or 512 MiB without one. A slot whose run does not fit in what is left is not offered to Cinderline until other runs end; the log says so once, and `cinderline status` shows the budget, what is reserved and which projects wait. A run larger than the whole budget runs only when nothing else does. Docker Desktop's memory is set under Settings, Resources; on macOS the runner sees only that VM, so other apps that fill the Mac's own memory still make macOS swap.

A project that needs a database brings it in that file. For a Laravel project with MySQL 8, as `.cinderline/compose.yml`:

```yaml
services:
  agent:
    image: cinderline-default:local
    environment:
      DB_CONNECTION: mysql
      DB_HOST: mysql
      DB_PORT: "3306"
      DB_DATABASE: laravel_testing
      DB_USERNAME: laravel
      DB_PASSWORD: laravel
  mysql:
    image: mysql:8.0
    environment:
      MYSQL_DATABASE: laravel_testing
      MYSQL_USER: laravel
      MYSQL_PASSWORD: laravel
      MYSQL_ROOT_PASSWORD: root
    volumes: ["mysql:/var/lib/mysql"]
    healthcheck:
      test: ["CMD", "mysqladmin", "ping", "--host=127.0.0.1", "--user=laravel", "--password=laravel"]
      interval: 2s
      retries: 30
volumes:
  mysql: {}
```

The `mysql` volume keeps the databases, users and grants the agent's setup made for the issue's later turns; without it each turn starts with a new server.

The agent's image here is the default image, under the fixed name `cinderline-default:local`. The runner makes sure that name exists before it uses a compose file, and points it at its own build; of two runners of different versions on one Docker, the last one to build or check the image wins. For another toolchain, see "A project's own toolchain" below.

A file is refused, with the reason in a progress line on the issue, when:

- a service sets a key outside `build`, `cap_drop`, `command`, `configs`, `cpus`, `depends_on`, `entrypoint`, `env_file`, `environment`, `expose`, `healthcheck`, `image`, `init`, `mem_limit`, `networks`, `pids_limit`, `platform`, `pull_policy`, `read_only`, `restart`, `secrets`, `shm_size`, `stdin_open`, `stop_grace_period`, `stop_signal`, `tmpfs`, `tty`, `ulimits`, `user`, `volumes` and `working_dir`. So no `privileged`, `cap_add`, `security_opt`, `runtime`, `devices`, `ports`, `network_mode`, `pid`, `volumes_from`, `extra_hosts`, `labels` and so on;
- a build sets a key outside `context`, `dockerfile`, `dockerfile_inline`, `args`, `target` and `additional_contexts`, or its service also sets `image`;
- a service has a bind mount, joins another network than the default one or sets options such as aliases on it, or is named `proxy` (in any case);
- a service's name or image starts with `-`;
- a volume is external or sets anything (`driver`, `driver_opts`, `name`, `labels`), or a network is external;
- a secret or config comes from the environment;
- a build context, Dockerfile, `env_file`, secret or config file lies outside the repository. A build context may also start with `https://`, `http://`, `git://`, `ssh://`, `docker-image://` or `service:`, without `..` in it; other schemes such as `oci-layout://` are refused, and so are `${` and `%{` left in a build path after compose filled in its variables. Symlinks in the repository are left out of the copy compose reads.

### A project's own toolchain

A project that needs a language or tool the default image lacks brings its own agent image (decision 2026-11-16-project-toolchains):

1. Put a Dockerfile and a `.cinderline/compose.yml` in the repository and merge them into the base branch. The runner reads only that branch. The agent service gets `build: .` to build the Dockerfile beside the file, or `image:` to pull a published image, but not both.
2. An admin sets the project's environment to `docker` in Cinderline.

The runner builds or pulls the image on its own machine before each turn. What the image needs:

- `/bin/sh` and a glibc or musl loader: the agent CLIs come from the runner's tools volume, so the image needs none of them. Mistral Vibe runs on glibc images only (Mistral ships no musl build), with its own Python from the tools volume, and needs `mktemp`. Antigravity CLI runs on glibc and musl images and needs `mktemp` and `ln`; it keeps its files in `$HOME/.gemini`, which each turn links to the project's state volume, and an image without a writable home for uid 1000 gets one in `/tmp` for the turn. It needs no git token either, because the runner fetches and pushes outside it. Install git anyway: the agents use it on their work.
- Everything writable for uid 1000:1000, which the runner runs it as: `HOME` and the caches of the toolchain. Either give uid 1000 a user with a home, or set `HOME` and the caches to `/tmp`.
- The toolchain at build time. During a turn the agent reaches only the hosts under "Network", and PyPI is not among them: add `pypi.org:443` and `files.pythonhosted.org:443` to the project's `allow_hosts` (`cinderline allow-host add pypi.org:443 --project KEY`) if its agents install Python packages.

The agent service's `command`, `entrypoint`, `user` and mounts are ignored; its `environment` is used. Other services, such as a database, start beside it as in the MySQL example above.

Examples, each a Dockerfile and a `compose.yml` to copy into `.cinderline/`. Each passes the check above:

- Go: this repository's own [`.cinderline/`](.cinderline/), with staticcheck and govulncheck, `HOME` in `/tmp`.
- Python: [`docs/toolchains/python/`](docs/toolchains/python/), with pytest and ruff in a virtual environment uid 1000 owns.
- Node: [`docs/toolchains/node/`](docs/toolchains/node/), whose `node` user is uid 1000 already.

Each `compose.yml` is the same three lines:

```yaml
services:
  agent:
    build: .
```

### What the check knows about the change

The project's check command runs in the clone with two environment variables (decision 2026-12-27-check-change-facts), so a script can skip what the change cannot affect. The runner itself skips nothing, and a script that ignores them runs as always.

- `CINDERLINE_BASE_COMMIT`: the full hash of the commit the branch is compared with, the merge base of the checked commit and the project's base branch.
- `CINDERLINE_CHANGED_FILES`: every path the whole branch changed since that commit, one per line, with deleted files and both names of a renamed one.

**A variable that is not set means the runner could not tell: run everything.** That happens when the base cannot be read, and for the list also when it is over 32,000 bytes or has a path with a newline or that is not UTF-8. A list that is set but empty means nothing changed. The check starts either way.

The paths come from the repository, so an agent chose some of them: always quote the variable, never `eval` it, and read it line by line, as a path may hold spaces, quotes or `$`.

A script that skips the browser tests when only docs changed:

```sh
set -e
npm test
if [ -n "${CINDERLINE_CHANGED_FILES+set}" ] &&
  ! printf '%s\n' "$CINDERLINE_CHANGED_FILES" | grep -qvE '^docs/|\.md$|^$'; then
  echo "Only docs changed: browser tests skipped."
else
  npm run test:browser
fi
```

## Update

`cinderline update` runs the install script above over the binary you run it from: it downloads the latest release, checks it against `checksums.txt` and replaces the binary where it is, leaving your `PATH` alone. The new binary then refreshes the tools volume and default image, and the running runner finishes its runs before it stops (press `s` and confirm with `y` to stop it at once, cutting them); `cinderline stop --drain` does only the last part. If the service is installed, `cinderline update` starts it again with the new binary. When an update fails after it replaced the binary, for example because Docker is off, run `cinderline update` again: it finishes the update of a runner that still runs the old version.

The runner also updates itself, unless `auto_update` is `"off"` (`cinderline auto-update off`, or the switch in Settings → Runner). Hourly it asks GitHub for the latest release of the repository the install script downloads from (over TLS; a `dev` build, or one with `CINDERLINE_DOWNLOAD_URL` set, never asks). When that release is newer and no project has anything in flight (no issue run, Project Manager run or Review upkeep), it installs it as Settings' Update button does: the same install script, the release's `checksums.txt` and no signature check, then the new binary refreshes the tools volume and default image and the runner restarts in place. After 24 hours of waiting for such a moment, counted from when this process first saw the release, it installs anyway and restarts once the runs in flight have finished, taking no new work meanwhile. A stop during that wait wins. A failed update (download, checksum, a folder it may not write, a new binary that does not answer `version`) is logged at Error, shown in Settings → Runner and the status until an update succeeds, and tried again at the next hourly check. The button and the automatic update never run at the same time.

When Cinderline needs a newer runner, it answers `426` with the minimum version. The runner then takes no new work for that project, logs one error and shows it in `cinderline status` ("cinderline needs runner ≥ X; run `cinderline update` and then `cinderline run`"), and asks again only once an hour.

Agent containers run the default image, which every machine builds itself from `images/default/Dockerfile`, on linux/amd64 and linux/arm64: the first time, which takes a few minutes, and again after an update that changed that file. PHP, Composer and Node have fixed versions; Debian's packages are those of the day it is built. When the build fails, the run waits for the next poll. Once per start, when Docker is fine, the runner removes the default and proxy images of its other versions, also a default image an older version pulled from ghcr.io; one a container uses stays, and so do `cinderline-default:local` and a pulled image with a version tag. A compose file that still names `ghcr.io/rodo-software/cinderline-runner-default` must switch to `cinderline-default:local`: that image gets no new versions and will be deleted.

## Build

```
go build ./cmd/cinderline
./cinderline version
```

## Checks

```
gofmt -l .
go vet ./...
staticcheck ./...
go test -race ./...
govulncheck ./...
```

See [AGENTS.md](AGENTS.md) and [docs/runner-rewrite-plan.md](docs/runner-rewrite-plan.md).

## CI secrets

The runner's agents push to `cinderline/<REF>` branches. Any CI secret that is available to every branch can be read by code an agent wrote and committed. The runner does not check this for you: `cinderline add` only reminds you. Check it yourself, per forge:

### GitHub

Move secrets from repository or organisation secrets to an environment (Settings → Environments) whose "Deployment branches and tags" is set to protected branches or selected branches, or has required reviewers enabled. Reference the environment with `environment:` in the workflow.

### GitLab

Mark CI/CD variables as "Protected" (Settings → CI/CD → Variables), for both project and group variables, so that only protected branches and tags receive them. Ensure `cinderline/*` is not a protected branch pattern.

### Forgejo / Gitea

Actions secrets have no branch protection: every workflow on every branch can read the repository's and its organisation's secrets, whatever its trigger. Keep deploy secrets out of both, for example by deploying from a separate repository the runner does not push to.

### Bitbucket Cloud

Repository and workspace variables reach every branch. Move them to deployment environments and restrict which branches or users can deploy (deployment permissions, Premium tier).

## A Cinderline on the same machine

The runner uses the project's Cinderline URL both from the host and, through the run's egress proxy, from agent containers (for MCP), so that URL must work in both places. Agent containers no longer get `host.docker.internal` (decision 2026-11-09-network-allowlist); the proxy reaches the URL's host because it is the project's Cinderline host.

- **Docker Desktop (macOS, Windows):** use `http://host.docker.internal:<port>`. Docker Desktop resolves that name on the host and in containers, and forwards it to the host's loopback.
- **Docker Engine on Linux:** `host.docker.internal` does not exist there. Use the Docker bridge address, usually `http://172.17.0.1:<port>`, and let the backend listen on it or on all addresses (for example `php artisan serve --host=0.0.0.0`): a backend that listens only on `127.0.0.1` is not reachable from the proxy.

## Licence

The runner is source available under the [Functional Source License, Version 1.1, ALv2 Future License](LICENSE) (FSL-1.1-ALv2): you may use, change and share it for any purpose except a competing commercial product or service, and each version becomes Apache 2.0 two years after its release. See also [NOTICE](NOTICE).
