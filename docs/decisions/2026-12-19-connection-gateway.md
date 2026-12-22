# Decision 2026-12-19-connection-gateway

- **Status:** Accepted
- **Date:** 2026-12-19
- **Source:** Willem, Q6 and Q8 of the app's feature "MCP jobs: connections, role-led runs and projects without a repository", decided in CL-863; built in CLR-476.

## Decision

1. **No agent ever holds a connection's credential.** A connection is a remote MCP server: a name, an address (`url`, and the `header` its credential goes in; none means `Authorization` with `Bearer `) and a fixed credential, or none. The credential is added by the **gateway**, in the run's proxy container, outside every agent container. The rule "Secrets never enter an agent container except the one model credential that run needs and its scoped token" stays as written.
2. **Where it runs.** The gateway is part of the proxy image (`images/proxy/cmd/main.go`, standard library only), on port 3129 of the run's internal network, beside the egress proxy's 3128. It starts only when `PROXY_GATEWAY` holds its configuration: `{"strict": bool, "connections": [{name, url, header, credential}]}`, given per turn. The configuration reaches the container through its environment, never its arguments (decision 2026-11-11-no-tokens-in-shell-arguments), and the proxy removes it from its own environment once read.
3. **What it forwards.** A request to `/<name>/rest?query` goes to the connection's `url` with `/rest` after its path and the query after its own, to the scheme, host and port of that `url` and to nothing else: its dialer refuses every other address. It drops `Authorization` and the credential's header as the client sent them, and sets the credential's header; a connection without a credential gets no header added. Bodies and answers stream both ways unbuffered, so server-sent events arrive as sent, and every other end-to-end header, `Mcp-Session-Id` among them, passes both ways. It adds no `X-Forwarded-*` header.
4. **What it refuses.** An unknown name (`404`), a path with a `.` or `..` segment, which would leave the connection's path (`400`), the methods `TRACE` and `CONNECT` (`405`, CLR-495: a server that answers `TRACE` echoes the request it got, the credential included), and a connection whose host the turn's host policy does not let it reach (`403`). Under `log` or `consent` a connection's host counts as approved by the app: public addresses only, a name resolving to a private address refused at each dial, as for `allow_hosts` approved in Cinderline, and never the runner's own machine. Under `strict` it must be on the runner's own allowlist (the proxy's local entries). A local entry is trusted under every policy, private addresses included, as in the proxy. A connection refused for its host is refused at start, logged once, and never served, so the caller can report it as failed. The connection's host is not added to the agent's own allowlist for it.
5. **It follows no redirect.** A redirect is returned to the client as it is; the credential never goes to the host it names.
6. **Its log.** Each refusal is one JSON line, `"msg":"connection refused"`, with the connection's name, the reason (`not_allowed`, `runner_machine`, `private_address`, `unknown_connection`, `bad_path`, `bad_method`) and the time, never a header or a body. The message differs from the proxy's `refused`, so the runner never reads it as a refused host.

## Reason

An agent reads what an outside system returns, and that text can carry instructions; an agent that holds a key can be talked into sending it anywhere it can reach. Outside the agent's container the credential can go only to the one address it was given for. Following a redirect would hand the credential, or the request it signs, to a host nobody approved, so redirects go back to the client, which reaches other hosts only through the egress proxy and without the credential.

## In a turn (runner 4, CLR-479)

The run's connections reach every agent turn as current.md says. An agent reaches the gateway at the plain `http://proxy:3129/<name>`: the address is on the run's internal network only, and the request carries no secret. The proxy lists `proxy:3129` among its local entries, so a client that sends plain http through `HTTP_PROXY` reaches the gateway as one that dials it directly.

**The plain `http` check, per client.** Each of the six clients already takes a plain `http` MCP address: the smoke check (`scripts/smoke-clients.sh`) gives every client its Cinderline server at `http://host.docker.internal:<port>/mcp` through the egress proxy, and its `mcp` check lists that server's tools. CLR-479 adds a `connection` check to the same turn: the same server as a connection at `http://proxy:3129/smoke`, whose tool the agent must call, reaching the server through the gateway with the connection's credential only. No client is known to refuse a plain `http` address, so no client's turns report connections as failed for it. The CLR-479 run had no Docker and no model keys, so the `connection` check's per-client result is Willem's next smoke run:

| Client | Plain `http` MCP address | `connection` check |
| --- | --- | --- |
| claude | accepted (smoke `mcp`) | to run |
| codex | accepted (smoke `mcp`) | to run |
| gemini | accepted (smoke `mcp`) | to run |
| opencode | accepted (smoke `mcp`) | to run |
| vibe | accepted (smoke `mcp`) | to run |
| agy | accepted (smoke `mcp`) | to run |

Should a client refuse, its connections are reported failed for that client's turns and the client is named here; no credential goes into a container to work around it.

## Left for later

Sign-in with OAuth; local MCP programs (stdio); a limit on which tools of a server an agent may call; connections for the check command.
