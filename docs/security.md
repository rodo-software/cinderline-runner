# Security

## Skill packages

A skill package (app decision 2026-11-26-skill-packages) is code from a public git repository that the issue names. The runner mounts it into the turns of the issue's run, only those of the agents the job gives it to when the job says so (decision 2026-12-28-skill-packages-per-agent), and the agent CLI runs it (decision 2026-11-26-skill-package-mounts). Treat a package like the repository's own code: it runs with everything the agent has.

### What a package can reach

The agent runs a package's code: Claude Code hooks, a Gemini CLI extension's hooks, an OpenCode plugin (which runs inside OpenCode itself), and any script a skill tells the model to run. That code runs in the agent's container, as the agent user `1000:1000`, with the same reach as the agent:

- **The turn's model credential.** This is the one key or sign-in token of the turn's client in the container's environment: an Anthropic key or `setup-token` token, an OpenAI key, a Gemini or Vertex key, an OpenRouter key, or the key of the runner's provider that the model names.
- **The client's state volume.** It holds that client's sessions for the project and its stored sign-in, if the project uses one. A comparison's entry or judge gets only its issue's own folder of it, and the sign-in when its turn runs on one (decision 2026-12-22-own-client-state). Config left there, such as a hook, runs in the project's later turns, but not outside a turn: the model lists and `login` start on an empty state (decision 2026-12-23-no-agent-state).
- **The runner's sign-in, read-write,** when it is the turn's credential. For a step that names no access, that is when the project has no key or sign-in of its own for the client, and the runner has no key for it. For a step that names the sign-in, as a lineup's entry can for Claude Code and Codex, it is when the project has no sign-in of its own, also when it has its own key (decision 2026-12-14-key-and-sign-in-at-once). For Claude Code only that one file of the runner's sign-in volume is mounted; for Codex the volume, which holds only the sign-in. In such a turn a package can read, and send, the account's refresh token, which outlives the run (decision 2026-11-30-runner-wide-credentials). Give a project its own sign-in to keep the runner's out of all its turns; its own key does so only for a step that names no access.
- **The run's scoped Cinderline token** (`CINDERLINE_TOKEN`), on the orchestrator's turns only. Workers and the Merge Resolver run without one (0122). With the token a package can do what the agent can through Cinderline's MCP server: read and write the issues of its run's tree.
- **The issue's clone, read-write.** What a package changes there is committed and pushed as the issue's work, through the push scan, and a person reviews it in the pull request. In a project without a repository it is the issue's folder instead, which nothing commits or pushes (see "Projects without a repository" below).
- **Read-only:** the project's repo volume, extra and linked repositories, the issue's attachments, the tools volume, the run's other packages and the runner CA's certificate, never its key (see "The runner's CA" in the README). The run's proxy, a separate container, holds the key of the turn's own intermediate CA, valid for 48 hours, never the CA's key.
- **The network, only through the run's egress proxy:** the client's provider, the project's Cinderline host, the package registries, the `allow_hosts` of config, and the hosts a person allowed for the issue (not on a strict runner).
  - These hosts accept data, so a package could send what it reads, including the credential and the token, to any of them.
  - It reaches nothing else: no forge and no host of its own.
  - The machine itself has no address on the run's internal network, so a process that ignores the proxy settings cannot reach a server that listens on all the machine's addresses, such as SSH or a database (CLR-600). **Engine 26.0.0 and 26.0.1 stay open on IPv6:** they leave IPv6 on in every container (CVE-2024-32473), so a process can still reach a server that listens on `::` through the bridge's link-local address. Update to 26.0.2 or later. Docker Desktop 4.29 has such an engine too, but there the address belongs to Docker Desktop's virtual machine.

It reaches nothing the agent cannot. No other secret enters the container: no forge token, no other client's key and no runner secret (AGENTS.md). The package's fetch ran outside the container, without a token.

### What keeps it in check

- **Pinned commit.** The app resolves a package's tag or branch to a commit once, and the runner fetches exactly that commit and refuses any other (2026-11-26-skill-package-fetch). A moved tag or a force-push upstream cannot change what runs. A new commit needs an admin's refresh in Cinderline, which the app logs.
- **Strict runners.** Under the `strict` host policy, a runner loads only the catalog packages its owner allowed with `cinderline allow-skill`, by name and URL. A catalog entry that later points elsewhere is refused again. A built-in package (one the job sends with `bundle`) is the exception: it loads under every policy, because its files come from Cinderline only, see "Built-in packages" below.
- **Read-only, never in the clone.** A package cannot change itself between turns, cannot change another issue's copy, and never ends up in the pull request. Loading it needs no install step and no network.
- **The proxy.** Nothing is added to the allowlist for a package. A host it tries is refused and reported to Cinderline as a refused host. On a strict runner nobody can open it from Cinderline, and under the default `consent` policy a person decides. Under the `log` policy (CLR-341) it is let through and only named in the run's log and page: that runner has no egress boundary, for packages or anything else.
- **Its own MCP servers stay off.** Claude Code runs with `--strict-mcp-config`, and Codex with `features.plugins=false`, so Codex runs no package hooks at all.
- **The container's limits.** The container runs with no capabilities, `no-new-privileges` and a memory limit without swap, and mounts only its own issue's clone.

### What does not keep it in check

- A package's hooks run on every turn without asking, and the agents run with every permission (`--dangerously-skip-permissions`, `--yolo`, `--auto`, Codex's bypass). Whether a package's code is safe to run is decided when an admin adds it to the catalog and a member attaches it to an issue. On a strict runner a catalog package is also decided when the runner's owner allows it; a built-in package is decided by Cinderline alone.
- The runner does not read or check a package's code. It checks only the fields that become paths and mounts.

## Built-in packages

A built-in skill package (ponytail, mattpocock-skills; app decision 2026-12-16-built-in-packages-from-the-app) comes with `bundle` in the job: the zip of its files, which the app holds at the package's pinned commit. The runner downloads and checks it exactly as a library skill's bundle (see "Skill bundles" below), except that a `SKILL.md` may be at its root, and never fetches the package's `url`, not even when the download or a check fails: the package then fails and the run goes on without it. Its files reach the runner from Cinderline's own API only, so a strict runner loads it without `cinderline allow-skill` (decision 2026-12-16-bundled-skill-packages). The unpacked files are copied into a package volume named from the zip's hash, with no network, and mounted as any package is; everything above about what a package can reach holds for it, hooks included.

## Library skills

A library skill (app decision 2026-12-01-library-skills) is one `SKILL.md` a person wrote in Cinderline's library, sent in the job as text. It is text from Cinderline, as the prompt is: the runner fetches nothing for it and runs nothing of it, so a runner with strict host blocking on loads it too, without `cinderline allow-skill`, which stays for packages only (decision 2026-12-01-library-skill-mounts). Treat it like the prompt: the model reads it and may act on it with everything the agent has (see "What a package can reach" above). It brings no hooks, but it may bring files, scripts among them: see "Skill bundles" below.

- **Checked before use.** Its name becomes a folder only after it passes a package's name rules; a text over the contract's length is refused. The runner never reads, changes or logs the text.
- **Per run, read-only, never in the clone.** It is written on the host in a folder of its run, mounted read-only into the turns (not the check) and removed when the run ends. It cannot change itself between turns, and it never ends up in the pull request.
- **Cannot replace a package.** It is mounted at `/library_skills`, a name no package can have. Where a client keeps one skill per name (Gemini CLI, OpenCode), a package's skill of the same name wins.

## Skill bundles

A library skill may come with a bundle: one zip the app made from the files a person uploaded with the skill (`scripts/`, `references/`, images), never a `SKILL.md`. The app checked it, but the runner unpacks it on the developer's own machine, outside any container, so it trusts nothing in it: not the paths, not the modes, not the sizes the zip declares. `internal/skillzip` unpacks it into an empty folder:

- **Checked first, written second.** Before anything is written, every entry of the zip's directory must pass: at most 300 entries; each path relative, `/` between at most 8 segments and at most 200 characters, each segment only `A-Z a-z 0-9 . _ -`, not `.` or `..`, not ending in a dot and not a Windows device name (`CON`, `NUL`, `COM1`, …, with any extension); no two paths equal when case is ignored; no path both a file and a folder; no `SKILL.md` at the root in any case; only regular files and folders, so a symlink, device or pipe fails. One failed entry fails the whole bundle.
- **Real bytes, not declared sizes.** Each file is copied through a reader capped one byte past 5 MiB, and the bundle fails when a file or the running total passes 25 MiB. The zip's declared sizes are not used for the caps, so a zip bomb writes at most a byte past a cap.
- **Cannot leave its folder.** Every file and folder is made through `os.Root`, so even a path that slipped past the check cannot reach outside the skill's folder.
- **Plain modes.** Files are `0755` when the entry has an execute bit, else `0644`; folders `0755`. No other mode bit, owner or time of the zip is kept.
- **All or nothing.** On any error the folder is emptied again, so a run never mounts half a skill.

How a bundle gets there (CLR-420):

- **Fetched by the runner, from Cinderline only.** The runner process downloads the bundle from the instance's own API with its runner token, at a URL built from the hash alone (`/skill-bundles/<sha256>`); no container fetches anything, so strict host blocking needs no `allow-skill` for it. The hash must be 64 lower-case hex characters and the size from 1 byte to 8 MiB before either becomes a path or a URL; otherwise the skill fails before any request.
- **Exactly the bytes the job named.** The body is cut off one byte past the job's size, and a body shorter or longer fails. The download goes to a temporary file whose SHA-256 must be the job's before it is renamed into the cache; one that does not match is removed and the skill fails, with no retry in the run.
- **A cache named by content.** The cache is `skill-bundles/<sha256>.zip` in the state folder, which only your user can read, shared by every project: the name is the content's hash, so two runs naming the same hash get the same bytes. A cached file is hashed again on every use and downloaded again when it does not match, so a changed file on disk is never unpacked. A bundle unused for 30 days, and a temporary file left for a day, are removed.
- **Never the text without its files.** Any failure, of the download, the hash or the unpacking, removes the skill's folder and reports the skill `failed`; the run goes on without it. The unpacked files are mounted read-only with the skill and removed with the run's folder at its end; the cache stays.
- **What the files can do.** A bundle's scripts run only when the agent runs them, in its container, with what the agent has and behind the same proxy, as a package's scripts. The runner never runs them itself.

## Connections and the gateway

A connection is a remote MCP server an issue's run may use, with a fixed credential, a sign-in (below) or none (decision 2026-12-19-connection-gateway). Its credential, or its sign-in's token, never enters an agent's container: an agent reads what outside systems return, and that text can talk it into sending a key it holds anywhere it can reach.

- **How it reaches the runner.** A person types it in Cinderline, which hands it to that person's own runner in the project in one poll's answer and forgets it once the runner confirms, or after five minutes; Cinderline keeps no copy (decision 2026-12-20-connection-credentials). Or it is typed on this machine with `cinderline key set connection:NAME --project KEY` or on the project's page. Besides the git token and runner token of a project added through a setup window (below), it is the one secret that ever passes through Cinderline: model keys never do.
- **Where it is stored.** In the keychain (or the 0600 fallback file), as the project's secret `connection:NAME`, in one entry with the `url` and `header` it arrived with. Never in `config.json` (which holds only the connections' names and addresses as Cinderline listed them last), a log line, a transcript or anything sent to Cinderline; it is redacted from the moment it arrives. `remove` deletes it, `rename` moves it with its address, and the runner deletes it when Cinderline no longer lists the connection, or lists it without a credential.
- **Only for its own address.** The runner serves a credential only for the exact `url` and `header` it was stored with. When Cinderline lists the same name at another address, the runner has no credential for it until a new one is typed for that address.
- **What someone who controls Cinderline can and cannot do.** They can read a credential typed into Cinderline while they control it, and make agents use a connection through their prompts. They cannot read a credential stored before, since the runner never sends one, and cannot redirect it to a server of their own, since a changed address gets no credential.
- **Where the credential is during a run.** In the run's proxy container only, beside the egress proxy, in its environment (`PROXY_GATEWAY`), never in its arguments. The proxy removes it from its own environment once read; `docker inspect` of the proxy container still shows it, as it shows `PROXY_CA`.
- **Who reaches it.** The gateway and the egress proxy listen on the proxy container's address in the run's internal network only, not on Docker's default bridge, the container's way out: another container on that bridge finds neither port there.
- **What the gateway does.** The agent reaches a connection at `http://proxy:3129/<name>/…`. The gateway forwards the request to the connection's address and to no other: the scheme, host and port of its `url`, under its path. It drops `Authorization` and the credential's header as the agent sent them and sets the credential's own. It refuses `TRACE` and `CONNECT`, because a server that answers `TRACE` would send the credential back in its answer. Answers stream back unbuffered, and MCP's own headers pass both ways.
- **What it refuses.** An unknown name, a path that would leave the connection's path, and a connection whose host the turn's host policy does not let it reach: under `log` or `consent` public addresses only and never the runner's own machine, under `strict` only a host on the runner's own allowlist. Such a connection is refused at start and never served. The agent's own allowlist does not gain a connection's host.
- **No redirect is followed.** A redirect goes back to the agent as it is, so the credential never reaches the host it names; the agent can follow it only through the egress proxy, without the credential.
- **What an agent's container holds during a turn with connections.** For each connection, an MCP server entry in its client's configuration: the connection's name and `http://proxy:3129/<name>`, an address inside the run's own network, with no header and no secret. Not the credential, not the connection's own address, and not `PROXY_GATEWAY`: not in its environment, its arguments, its mounts or any file. The `check` step's container has no gateway and no connection, and a turn of a run without connections has neither. A connection is also given to a worker without a Cinderline token, so a turn without Cinderline access can still use it.
- **What it logs.** One JSON line per refusal with the connection's name, the reason and the time, never a header or a body.
- **What it does not stop.** Whatever the agent sends to a connection reaches that server with the credential: the server, and what it does on the agent's behalf, is trusted as far as the person who added the connection trusts it. What the server answers is data the agent reads, as any web page.

### Signing in

A connection may authenticate with a sign-in instead of a fixed credential (decision 2026-12-22-connection-sign-in). To start, to finish and to renew one, the daemon itself sends requests from your machine, outside any container, to addresses that a third party's server names.

- **When, and to which hosts.** Only when an admin started a sign-in in Cinderline for a connection the project lists with one: the connection's own host, the host of its protected resource description, and the first sign-in server that description names, with its registration address. No token and no secret of the runner goes along. Once the admin approved, one request goes to that server's token address, as recorded at the start: it has the one-time code, the runner's half of the sign-in and the client's id, with its secret if registration gave one. It is sent only when the browser came back from the server that was recorded. Later, when the access token is needed and is about to end or was refused, one request goes to that same recorded address, with the renewal token and the client's id and secret; nothing is looked up again.
- **The address rule.** `https` only, without user info. Public addresses only: a private, loopback or link-local address and the runner's own machine are refused, by name and again at each connect on the address the name resolved to, so a DNS answer cannot get around it. A host the project's agents may reach by your own configuration (the instance, the package registries, `allow_hosts`) is trusted with a private address, as in the gateway. The addresses the browser and the token request go to must pass the same rule before the browser leaves, except what their names resolve to: that is checked when the runner connects.
- **No redirect is followed, and no HTTP proxy is used.** A redirect fails the sign-in.
- **Limits.** 10 seconds per request, 256 KiB of an answer's body and 64 KiB of its headers.
- **What is never logged.** A header, a body, or an address a server named. A line has the connection's name and address, the step that failed and the reason.
- **What is kept.** The runner's half of the sign-in (the PKCE half) and a client secret, if registration gave one, stay in the daemon's memory until the code is swapped, or for ten minutes, until the first poll answered after that. The tokens, and that client secret, are then in the OS keychain or the fallback file, bound to the connection's address, as the runner's other secrets are. No container ever holds the renewal token, not even the run's proxy. All of these and the one-time code are redacted. The runner sends none of them to Cinderline, which gets only the address for the admin's browser and how the sign-in ended; the one-time code comes through Cinderline and is worth nothing without the runner's half.

During a run the gateway adds the access token as it adds a fixed credential, and everything under "Connections and the gateway" holds. What differs is how the token gets there:

- **The token channel.** The gateway asks the daemon for the connection's access token at each request and keeps none. The two talk over the standard input and output of a `docker exec` that the daemon runs in the turn's proxy container, for as long as the turn. Nothing listens on your machine for it, and no secret opens it.
- **Who can use it.** Only a process in the proxy's container: the channel enters there by a unix socket that exists in that container's own network namespace only. An agent's container and a compose service have their own, and the egress proxy cannot connect to it.
- **What it carries.** Access tokens of that turn's own sign-in connections, and the token a server refused. No renewal token. The tokens are in no container's environment, arguments or files, and not in Docker's log of the proxy.
- **What an agent can still do.** Use the connection during its turn, as with a fixed credential. When the sign-in is over, the gateway refuses its requests and logs one line with the reason `signed_out`.

## The local web page

The runner serves a web page that shows its runs and changes its config and secrets (decision 2026-11-26-local-web-page; how to use it is in the README, "The web page"). Whoever gets into the page can do almost everything the `cinderline` commands can: add and remove projects, set and delete tokens and keys, open hosts to the agents, open a setup window, and stop or update the runner. These are the checks that keep everyone else out.

### Who can reach the port

- **Only the machine itself.** The page listens on `127.0.0.1` only, on port 7420 unless `web_port` says otherwise, and has no setting for any other address. It speaks plain HTTP, because the traffic does not leave the machine. Reaching it from another machine takes an SSH tunnel, which SSH encrypts, and the token is still needed there.
- **Not the agents.** Agent and check containers are on an internal Docker network whose only way out is the run's egress proxy, and a container's own `127.0.0.1` is not the machine's. The proxy refuses the runner's own machine (`localhost`, loopback addresses, `host.docker.internal`) and reports it as `runner_machine`. The one exception is the exact port of a model provider on the same machine, for a turn that uses it, and the config refuses such a provider on the page's port. `allow_hosts` never takes the runner's own machine, and a host Cinderline opens for an issue never does either. Tests in the proxy and the run prove that agents cannot reach the page's port.
- **Other users of the machine** can connect to the port. For them the token is the lock.

### The token and the cookie

- The token is 32 random bytes, written as hex in the file `web-token` in the state folder, which only your user can read (`0600`). It is made the first time it is needed. `cinderline web --new-token` replaces it. The page reads the file on every request, so a replaced token shuts out every open page at once.
- `cinderline web` prints the page's URL with the token (`http://127.0.0.1:7420/?token=…`) and opens it, but only when the running runner says it serves the page there: another program that took the port, such as another user's, does not get the token.
- To open it, the command gives the browser a small HTML file in the state folder that only your user can read (`0600`, a new name each time) and that sends the browser on to that URL. The URL itself is never a program's argument, because every user of the machine can read those (decision 2026-12-25-web-opens-a-file). The runner removes the file as soon as the page is reached with the token, the command does after 15 seconds otherwise, and the next `cinderline web` removes any that was left.
- With the right token, the page sets a cookie and answers with a small page that goes on to `/`, so the token leaves the address bar. It is no redirect, because browsers would not send the cookie along after one that a local file started. The cookie is `HttpOnly`, so scripts cannot read it, and `SameSite=Strict`, so other sites cannot send it. It lasts until the browser is closed. Tokens are compared in constant time.
- Every other request needs that cookie. Without it, or with a wrong token, the answer is `401`, with a line that says to run `cinderline web`.
- The URL with the token is a password: it can stay in the terminal's scrollback and in the browser's history. Anyone who has it and can reach the port gets in. Replace the token with `--new-token` if it leaked.

### Host and origin checks

- **Host.** The `Host` header must be `127.0.0.1:<port>` or `localhost:<port>`, else the answer is `403`. This stops DNS rebinding: a web page on a domain the attacker points at `127.0.0.1` sends its own domain as the Host.
- **Origin.** Every request that is not `GET` or `HEAD` must come from the page itself: an `Origin` header of `http://<that host>`, or `Sec-Fetch-Site: same-origin`, else `403`. Together with the `SameSite=Strict` cookie, this keeps another site open in the same browser from changing anything.

### The debug MCP server

`POST /mcp` on the same port is the debug MCP server (decision 2026-12-04-debug-mcp; how to use it is in the README, "The debug MCP server"). Its tools only read, and only what the page shows: the transcripts and the runner's log, redacted when they were written. They change nothing.

- **Off until you ask.** Its token is the file `debug-token` in the state folder (`0600`), made only by `cinderline debug-mcp`. Until that file exists, every request is refused with `401`. `cinderline debug-mcp --new-token` replaces it, and the server reads the file on every request.
- **A bearer token, not the page's.** A client sends it as `Authorization: Bearer …`; there is no cookie and no sign-in. It is a different token from the page's: with it nobody can open the page or change config or secrets, and the page's token and cookie do not open `/mcp`.
- **The same port, so the same reach.** Only the machine itself, never the agents, and the `Host` check as for the page. A request whose `Origin` header names another site is refused with `403`; an MCP client sends none, and no other site's page knows the token.
- **What it gives away.** Whoever holds the token and can reach the port can read the transcripts' texts, 200 characters of each event, and the log. The command that adds the server to Claude Code holds the token and is stored in Claude Code's config; replace the token if it leaked.

### Secrets are write-only

The page can set and delete a project's runner token, git token and model keys, and a provider's key. It shows whether each one is set, never its value. No request returns a value, and no error message holds one. A value you type goes once, over loopback, to the runner, which stores it in the keychain or the fallback file, the same way `cinderline key set` does.

### The setup window from the page

The page can make a setup code, as `cinderline setup-code 1|24` does, and close the window, as `cinderline setup-code close` does, through the same functions (see "The setup window" below). Whoever gets into the page can therefore let an admin of a Cinderline workspace, at an address they type, add a project to this runner for up to 24 hours, and that project's runs then spend this runner's model keys and sign-ins: no more than they could do by adding the project on the page themselves. Making and closing a code keep the cookie, Host and origin checks of every other change, and only 1 or 24 hours are taken. The code is in the answer to the request that made it and nowhere else: the status the page reads names the window's address, its state, its end and what came through it, never the code, and no request returns it later. A new code ends the open one first.

### What the transcripts hold

To show runs after they ended, the runner keeps a transcript of each run:

- **What is in it.** Each step's outcome. For an agent turn: the prompt Cinderline sent, which includes the issue's text and comments, and every line the agent's CLI printed. Those lines hold the agent's text, its tool calls with their input and results (and so the contents of files and the output of commands the agent ran), and its token counts and cost. The check command's output. The hosts the proxy refused, with the method and URL of the first request where the proxy read it.
- **Redacted.** Every line passes the same redaction as the log before it is stored or sent to the page: every secret the runner holds is replaced by a marker, also in base64, hex and URL-encoded form. Nothing on the page or on disk shows a line unredacted. Redaction is a second line of defence only. It skips values shorter than 16 characters, and it cannot know a secret the runner does not hold, such as one an agent read from the repository.
- **Where it is.** `transcripts/<project id>/<issue>/<run>/` in the state folder, one file per step, one JSON object per line. The folders are `0700` and the files `0600`, so only your user can read them. They never go to Cinderline.
- **How long it stays.** As long as `transcript_days` says (14 by default), and only while all transcripts together stay under `transcript_max_size` (1 GB by default). Past that limit, the oldest runs are removed first. With `transcript_days` 0, a run is removed as soon as it ends. `cinderline uninstall` removes the state folder with all transcripts.
- **Live CPU and memory** of a run's containers are read only while a page shows that run, and are kept in memory only.

## Projects without a repository

A project added without a repository runs each issue in a folder of its own at the place a clone would be, `/runs/<REF>` in the project's runs volume (decision 2026-12-20-no-repository):

- **A cache the runner may lose, like a clone.** It is made empty at the issue's first run, kept for its follow-ups while the issue's session is kept, and removed when a clone would be. Docker's data, a lost volume or the tidy can take it at any time, and then the next run starts a fresh session in an empty folder. Nothing in it is committed, pushed, backed up or sent to Cinderline; only the files an agent leaves in `/outbox` are attached to the issue, and a connection carries what else must last.
- **Its own issue's only.** A turn mounts only its issue's folder, as it mounts only its issue's clone, and no repo volume; another issue's turn never sees it. A Project Manager conversation has a folder of its own the same way.
- **No git, no forge.** The runner runs no git in it and calls no forge for the project, so there is no push scan: what an agent writes there stays on this machine until the folder is removed.

## The setup window

A setup window lets an admin of a Cinderline workspace add a project to this runner from the app, without typing anything on this machine (decision 2026-12-21-setup-window).

- **Who opens one.** Only someone at the runner: `cinderline setup-code 1` or `cinderline setup-code 24` makes a setup code on this machine, for one Cinderline address, valid 1 or 24 hours by the runner's own clock. The window is open once an admin entered the code in that Cinderline, and every admin of that workspace may use it. A new code ends the earlier one: there is one window at a time.
- **What the app can do while it is open.** Add a project to this runner, at the window's address only. The runner adds it as `cinderline add` does, with the same checks: the runner token against the app, that the project is not added yet, the repository, its forge. The project then runs on this runner's own model keys and sign-ins, so the issues of the admin who entered the code, the only ones it works on there, spend them (decision 2026-12-24-runner-per-person). The git token of that project is typed in the app and passes through it once, on its way to the runner: whoever controls the app while the window is open can read it, as a connection's credential.
- **What it cannot do.** Open a window, keep one open or extend it: no answer moves its end. Reach the runner after the window ended: the runner stops asking and forgets the code at its end, at `cinderline setup-code close`, or when the app says it closed, and drops an answer that arrives after that, with the items not added yet. Change anything else: no existing project, allowlist, host policy, allowed skill package, extra repository, model key or sign-in. A field of an item that names an address, or any field the runner does not know, is ignored; an item of a kind it does not know is refused.
- **What it leaves behind.** The project's runner token and git token are stored as `add` stores them, in the keychain or the 0600 fallback file, and redacted from the moment they arrive. They are in no log line, transcript, `config.json` or request to the app. The runner's log names each item it handled, with the project's key and what came of it.
- **Who opens one, on the page.** Settings, "Set up from Cinderline", makes the same code behind the page's own checks (above, "The setup window from the page"), and shows it once.
- **Advice.** Choose 1 hour unless you need longer, and close the window with "Close now" on the page or `cinderline setup-code close` once the project is added. The Overview shows a window while it is open, so one left open is seen.

## A workspace that moves to another server

A server can tell the runner that a workspace moved, and to which address. The runner then sends its runner token to that address, so it checks the address first (decision 2026-12-27-follow-moved-workspace): a name under `cinderline.dev`, fixed in the code; the same public address from at least two of three DNS services, asked over HTTPS; a connection to that address with a valid certificate for the name and no redirect; and a proof that the server has the token already.

- **What the new address gets before the proof is right.** The token's number, a random value and the runner's version. Never the token or a part of it. A server that fails a check gets nothing more.
- **Whoever controls the old server** can only name addresses under `cinderline.dev`, and has the runner token's hash already.
- **Whoever controls this machine's DNS or network** cannot point the name elsewhere: the addresses come from the three services over HTTPS, and the certificate must be valid for it.
- **Whoever controls a name under `cinderline.dev`,** with its DNS and a valid certificate, fails at the proof. It covers the host name the runner connected to, so they cannot pass on the real server's answer for their own name.
- **What the DNS services learn.** That this machine's address asks for the new server's name. Nothing about the project, the token or the runner.
- **What the proof gives away.** Someone who listens in at the new address could try to guess the token from it. The token's secret is random and too long for that.
- **What it does not protect against.** Someone in the middle with a certificate for the new name that this machine trusts, such as a program that opens all HTTPS traffic: they can pass the real server's proof on and read what follows, as they can with every other request of the runner. And someone who has the database of a Cinderline server, with the hashes of its tokens, and a name under `cinderline.dev` with a valid certificate can make the proof.

## Updates

The runner updates itself by default (decision 2026-12-05-auto-update; `cinderline auto-update off` or the switch in Settings → Runner turns it off). Every hour it asks GitHub's API, over TLS, for the latest release of the repository the install script downloads from. When that release is newer than the running one, it runs the same install script as `cinderline update` and the Update button: the script downloads the release's archive and `checksums.txt` from GitHub over TLS, checks the archive against it and replaces the binary. There is no signature: whoever can publish a release on that repository, or change its files on GitHub, can put code on every runner that updates. The checksum guards against a broken download, not against such a release. The update runs only while nothing runs, or after 24 hours of waiting, and then lets the runs in flight finish before the restart. A `dev` build, or one with `CINDERLINE_DOWNLOAD_URL` set, never updates itself.
