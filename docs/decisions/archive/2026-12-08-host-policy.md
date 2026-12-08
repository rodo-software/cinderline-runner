# Decision 2026-12-08-host-policy

- **Status:** Accepted
- **Date:** 2026-12-08
- **Source:** Willem, CLR-341 (the issue, and answer B to its question on what log-only lets through and where it logs).

## Decision

1. **One runner-wide host policy.** `config.json`'s `host_policy` is `log`, `consent` or `strict`; absent is `consent`. It replaces `strict_hosts`: an older runner's `strict_hosts: true` is read as `strict`, and the next write leaves `strict_hosts` out. `cinderline host-policy [log|consent|strict]` shows and sets it, and so does Settings → Hosts and skills, which asks for confirmation before `log`. `strict-hosts on|off` is gone.
2. **`consent` and `strict` are what was there.** `consent` is the default allowlist with *Yes, this run* in Cinderline (2026-11-17-hosts-from-cinderline). `strict` is what `strict_hosts` on was: the report's `strict_hosts` is true for it only.
3. **`log` opens every public host.** The run's proxy lets the agent reach any `host:port` that is not the runner's own machine. Such a host is dialled as an app approval is, at public addresses only, so private, loopback, link-local and unspecified addresses stay refused and reported as before. The proxy never decrypts such a host. It logs each one on no allowlist once per turn as `opened`.
4. **Where it is logged.** Each opened host, by `host:port` only, goes to the runner's log (`host opened`, with project and issue) and to the step's transcript (`opened`), shown on the run's page and by the debug MCP server. A step keeps the first 20, once each.
5. **Reported to Cinderline.** Willem chose that the runner also reports the opened hosts to Cinderline (option B). The app's contract added the fields (CL-646) and the runner sends them since CLR-398: a `run`, `resolve` or `check` step's opened hosts as `last.opened`, at most 20, and the policy in every poll as `host_policy`, with `strict_hosts` kept for older apps.

## Reason

Some projects need hosts that cannot be known in advance, and asking a person for each one stops the run. The log-only policy trades the egress boundary for that: a prompt-injected agent can then send its model key, its scoped Cinderline token and the code to any host. The runner's own machine and private addresses stay closed, as for app approvals, because they hold the page, Docker and the user's network, which no project needs from an agent. One setting with three values replaces two booleans whose fourth combination would mean nothing.
