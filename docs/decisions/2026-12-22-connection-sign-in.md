# Decision 2026-12-22-connection-sign-in

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, Q1 to Q3 of the app's CL-1074 (app decision 2026-12-22-connection-sign-in, which also holds the answers not chosen). The facts below were checked in CLR-543; the runner's part is built from CLR-544 on.
- **Amends:** takes "Sign-in with OAuth" off "Left for later" of [2026-12-19-connection-gateway](2026-12-19-connection-gateway.md) and "OAuth sign-in" off that of [2026-12-20-connection-credentials](2026-12-20-connection-credentials.md). Everything else in both stands.

## Decision

1. **The runner runs the sign-in; the app only carries the browser** (Q1). The runner finds the sign-in server, registers, makes the PKCE pair, reports the sign-in address, swaps the one-time code for tokens, stores and renews them. No token reaches the app, and no agent holds one: the gateway adds it outside every agent container.
2. **One sign-in per connection** (Q2). Every run that carries the connection uses it, whoever queued the ticket. A new sign-in replaces the old one.
3. **Automatic registration only** (Q3). By the app's published client document where the sign-in server reads them, else by registration on the spot. A server that takes neither is refused with a reason. A client id and secret typed by hand is a follow-up.

## Where a sign-in is kept (CLR-544)

- **What.** The access token and its end, the renewal token, the issuer, the token address, the client's id and, only where registration on the spot gave one, a client secret (`secrets.SignIn`). Nothing else of a registration's answer is kept: a renewal needs no more. All of it is bound to the connection's `url` alone, as a sign-in has no header of its own.
- **The kinds.** `connection-sign-in:NAME` is the main entry. `connection-sign-in-access-a:NAME`, `connection-sign-in-renewal-a:NAME` and the same two with `b` hold the tokens of a split one. `secrets.Kinds` names all five for `remove`, `rename` and `uninstall`.
- **The split.** Up to 2,560 bytes, everything is in the main entry. Over it, the two tokens each go to an entry of the slot, `a` or `b`, that is not in use; the main entry, written last, names the slot and holds a SHA-256 of both tokens; then the older entries are deleted. Two slots, so a runner that stops halfway still holds the older sign-in whole. The sum, so a lost or stale entry makes the sign-in "not found" and never half of one. A token, or the rest together, over 2,560 bytes by itself is `secrets.ErrTooLarge`, found before anything is written.
- **One name by hand.** `key list`, `key delete` and the page name a sign-in `connection:NAME`, as they name a credential: a connection has only one of the two. `key delete` removes both, whatever the app lists.
- **At a changed address** a sign-in is deleted, where a credential is only not served (decision 2026-12-20-connection-credentials): the contract asks for it, and nobody can type an old one again.
- **The report** has no `sign_in` on its `mcp_servers` entries, as the contract has none there: `credential` true is what says it is held. A connection whose sign-in is not held was left out at first; since CLR-547 it is listed with `credential` false, as the contract says of a lapsed one. The app reads both the same.

## How a sign-in starts (CLR-545)

What the specification leaves open, or the contract has no word for, is settled so:

- **The first request** to the MCP server is a `POST` of `server/discover`, which every server of 2026-07-28 has: that version answers a `GET` with `405`. Only a `401`'s header is read, and never a body. A `5xx` or `429` ends the sign-in as `unreachable`; any other answer sends the runner to the well-known addresses.
- **An address the `401` names** is the only one tried. The well-known addresses are for a server that names none.
- **From one address to the next.** Any failure sends the runner on to the next well-known address. When none is usable, the gravest failure is reported: `address_refused`, else `unreachable`, else (every one a `4xx`) `no_sign_in_server` for the protected resource description and `unreachable` for the sign-in server's.
- **A description of something else**, its `resource` or `issuer` not identical, is not used and counts as `unreachable`: `issuer_mismatch` is the contract's word for the browser's return only.
- **Several sign-in servers**: the first is taken.
- **PKCE before registration**, so a server without S256 gets no registration it cannot use.
- **A registration refused** with a `4xx` (not `429`) is `registration_by_hand`: the server registers, but not us.
- **`resource`** is the connection's address with the host in lower case and without a fragment, its path, trailing slash and query as they stand, also where the description was found at the host alone.
- **`offline_access`** is added to a scope, never sent alone: that would ask for less than the server's default.
- **A query the sign-in address already has** is kept; a parameter of ours replaces one of the same name.
- **An item the block does not list that way** is `address_refused`: the contract has no better word, and the app no longer shows such a sign-in.
- **Kept besides what the ticket lists**: whether the sign-in server promises `iss` on the return, as the table under "The issuer check on the browser's return" needs it.
- **While the loop drains** no sign-in starts: its half would be lost with the loop. The app repeats the item to the next one.
- **The host policy** does not count: it is about what agents reach. Under `strict` a sign-in can be made for a connection that no run loads until its host is allowed.
- **No HTTP proxy**: behind one the address check would see only the proxy. On a machine whose only way out is a proxy, a sign-in is `unreachable`.

On 2026-12-22 the code found the sign-in servers of Linear, Notion and Sentry and made a sign-in address for each, through a run container's proxy; nobody opened one.

## How a sign-in is finished (CLR-546)

- **The issuer check** is the table under "The issuer check on the browser's return", before the code goes anywhere. An `iss` that is there but empty is compared too, so it is refused also where the server promised none.
- **The token request** has the `client_id` in its body and, where registration gave a secret, the `client_secret` too: a server of OAuth 2.1 must take it there (2.4.1), and HTTP Basic is its choice. So the method a registration answers with is not kept. A server that takes a secret in Basic only refuses the swap.
- **What the answer comes to.** A `4xx` (not `429`), or an answer without an access token, is `code_refused`. A `5xx`, a `429`, an unreadable or too large answer, or a `token_type` other than `Bearer`, a missing one included, is `unreachable`. A redirect or an address that may not be asked is `address_refused`.
- **The end of the access token** counts from before the request. An `expires_in` that is missing, zero or negative names no end; a number in quotes is read; at most ten years is kept.
- **Once.** The runner's half is dropped as the swap starts, or as the issuer check fails. What stays for the rest of the ten minutes is the id and its answer, so the same item again gets it. An item that arrives while its swap runs is not answered.
- **A connection that leaves the block during the swap**: the swap is ended and nothing it gives is stored. The item is `address_refused`, as at a start.
- **Tokens that no store took**, for another reason than their size, are `code_refused`: the contract has no better word, and starting again is what helps. Tokens the keychain took are `done` when they are the ones served, also when the fallback file could not be read or written. An older copy that stays in that file is served before them, so then the sign-in is `code_refused` too (CLR-601).
- **While the loop drains** a finish item is still taken, as only this loop has its half. A loop, also one that is stopped, ends only once a swap in flight is done and its tokens are stored, at most ten seconds later (CLR-568). A loop that ends before the report says `done` still loses that answer: the next one answers `code_refused`, and the sign-in is held and served although Cinderline shows the failed try.

## How a sign-in is renewed (CLR-547)

- **One function**, `accessToken`, gives a connection's access token. It reads the store at each call, so a new sign-in or a delete counts at once.
- **The margin** is one minute before the token's end. A token that lives no longer than that is renewed at every call. One without an end is used until the server refuses it, and one without a renewal token until its end.
- **What ends a sign-in.** `invalid_grant`, with any `4xx` or a `200`; an access token that ended with no renewal token held; and one the MCP server refused with no renewal token held, as nothing is left to try. The report says `credential` false for an ended one without a renewal token even before anyone asks for its token.
- **What ends nothing.** Everything else: no answer, a `5xx`, a `429`, a redirect, an unusable answer, tokens too large for the store, and any other refusal. So a sign-in server that forgot the client (`invalid_client`) leaves the sign-in reported as held while each renewal fails, with a log line; an admin then signs in again unasked. The ticket names `invalid_grant` alone, and a server that reads client documents may answer `invalid_client` only because it could not fetch the document just then.
- **A refused token** is renewed once. Where the server gives the same token again, a second refusal of it renews nothing.
- **A sign-in made or deleted during a renewal** stands: the renewal's outcome is stored, or the sign-in deleted, only while the one it was for is still held (`secrets.ReplaceSignIn`).
- **The order of writes.** The new tokens are stored whole before the old ones go and before any caller gets the access token. What no order can help: the server ends the old renewal token as it answers, so a runner that is killed, or an answer that is lost, between that and the store needs a new sign-in. A plain stop waits for the renewal, at most ten seconds.

## How a run uses a sign-in (CLR-548)

**The token channel.** For each turn with a sign-in connection the daemon runs `docker exec --interactive <the run's proxy> /proxy tokens`. That process joins its standard input and output to the gateway, over an abstract unix socket (`@tokens`) inside the proxy's container. The gateway writes an ask per request, a JSON line with a number, the connection's name and the last token its server refused; the daemon answers with the access token, or that the connection is signed out.

- **Why this one.** The other way was a small HTTP server in the daemon, which the proxy calls at `host.docker.internal` with a secret from `PROXY_GATEWAY`. On Linux that server must listen beyond the loopback address, and there an agent's container reaches the machine through its own network's bridge: only the secret would keep it out, and a firewall of the machine may stop the proxy too. The `docker exec` needs no port on the machine and works wherever `docker` does, a remote daemon included.
- **Who can use it.** The abstract socket is no file and no port, and exists only in the proxy container's own network namespace, which no other container shares: a compose file may not set `network_mode`. The egress proxy dials TCP only, so it is no way in. So no secret authorises the channel, and there is none that could leak: `PROXY_GATEWAY` says only `sign_in`.
- **What it gives.** The daemon answers for the turn's own sign-in connections only, with an access token and never a renewal token. `docker logs` holds nothing of it, as the output of a `docker exec` is not logged.
- **How long.** It ends before the turn's proxy is removed. When it breaks during the turn, the daemon logs that and opens it again after 5 seconds. A request waits at most 30 seconds for a token, then gets `502`.
- **No token is kept in the gateway.** It asks at each request, so a renewal, a new sign-in or a delete counts at once and no end has to be told. The price is a read of the keychain per request.
- **A `401`** goes back to the agent unchanged, and the gateway tells the daemon at once. It also sends the refused token with each later ask, so a request that overtakes that message still gets a new token. A server that answers `401` to every token makes one renewal per request of the agent.
- **Signed out** is `403`, not `401`: a client that reads a `401` would start a sign-in of its own.

**The smoke check.** Turn 1 has a second connection, `smoke-sign-in`, at the same server, whose bearer token the gateway gets over the channel; its line is `connection-sign-in`. The CLR-548 run had no Docker and no model keys, so every result is Willem's next smoke run:

| Client | `connection-sign-in` check |
| --- | --- |
| claude | to run |
| codex | to run |
| gemini | to run |
| opencode | to run |
| vibe | to run |
| agy | to run |

What the run did check: `TestIntegrationConnection` with the real proxy binary, its socket and `proxy tokens`, but with a script in place of `docker` and no containers. That an agent's container has no such socket is in the same test, and is first proven when CI runs it with Docker.

## Reason

Many MCP servers offer no fixed token: they send a person through a sign-in and give tokens that expire. Those could not be a connection. With the runner doing the sign-in, a leak of the app exposes no token.

## Terms

- **Sign-in** (of a connection): it authenticates with tokens the other tool gave after an admin approved there. `sign_in` in the contract and the code.
- **Sign-in server**: the OAuth authorization server an MCP server names for itself.
- **Client document**: the public JSON page by which the app says who Cinderline is and where a browser may be sent back (OAuth Client ID Metadata Document). Its address is the `client_id`.
- **Return address**: the one address of the app that a sign-in server sends the browser back to (the OAuth redirect URI).
- **One-time code**: the authorization code. Worth nothing without the runner's PKCE half.
- **Pending sign-in**: one that was started and is not yet done or failed. The app gives it a random id, which is also the `state` of the sign-in address.
- **Renewal token**: the OAuth refresh token.

## The version the runner follows

**MCP specification 2026-07-28**, the latest released version: `modelcontextprotocol.io/specification/latest` redirected to it on 2026-12-22, and its GitHub release is of 2026-07-28 and no pre-release.

The draft read the same day differs from it on authorization in one point of substance: it follows version 03 of the client document text (`draft-ietf-oauth-client-id-metadata-document`) instead of version 00. What that changes is under "Registration".

Sources are named as follows. All were read on 2026-12-22.

- The specification's pages: [Authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization), [Discovery](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/authorization-server-discovery), [Registration](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration) and [Security](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/security-considerations), each followed by the section's title.
- The texts it builds on: RFC 6749, 7591, 8414, 8707, 9207 and 9728, OAuth 2.1 (`draft-ietf-oauth-v2-1-13`), the client document text (00 or 03), and OpenID Connect Discovery and Registration 1.0.
- [Best practices](https://modelcontextprotocol.io/docs/2026-07-28/tutorials/security/security_best_practices): MCP's Security Best Practices, a guide beside the specification.

**Not stated** marks a point these texts leave open.

## What the specification demands of a client

### Finding the protected resource description

- The client **must** be able to read the `WWW-Authenticate` header of a `401` and **must** use its `resource_metadata` address when it is there (Discovery, "Protected Resource Metadata Discovery Requirements").
- Without that address it **must** try the well-known addresses in this order (same section). For `https://example.com/public/mcp`:
  1. `https://example.com/.well-known/oauth-protected-resource/public/mcp`
  2. `https://example.com/.well-known/oauth-protected-resource`
- The description's `resource` **must** be identical to the address the client asked the MCP server at, when the `401` named the description. When it was found at a well-known address, `resource` **must** be identical to the address that well-known address was made from: for the second one above, `https://example.com`. Otherwise the description **must not** be used (RFC 9728, 3.3).
- The description names at least one sign-in server in `authorization_servers`. With several, the choice is the client's (Discovery, "Authorization Server Location").
- Not stated: whether to try the well-known addresses when the address in the header fails.

### Finding the sign-in server's description

- The client **must** support both forms, OAuth's and OpenID Connect's (Authorization, "Overview"), and **must** try them in this order (Discovery, "Authorization Server Metadata Discovery").
  - For an issuer with a path, `https://auth.example.com/tenant1`:
    1. `https://auth.example.com/.well-known/oauth-authorization-server/tenant1`
    2. `https://auth.example.com/.well-known/openid-configuration/tenant1`
    3. `https://auth.example.com/tenant1/.well-known/openid-configuration`
  - For an issuer without a path, `https://auth.example.com`:
    1. `https://auth.example.com/.well-known/oauth-authorization-server`
    2. `https://auth.example.com/.well-known/openid-configuration`
- The description's `issuer` **must** be identical to the issuer the address was made from; if not, the client **must not** use the description (same section; RFC 8414, 3.3).
- Not stated: which failures of one address send the client on to the next.

### Registration

- **Order.** A client that supports all of them **should** take: a client id it already has for that server; the client document, where the sign-in server's description says `client_id_metadata_document_supported`; registration on the spot, where it has a `registration_endpoint`; and last, asking the user (Registration, opening section). By decision 3 the runner has only the second and the third.
- **By hand.** A client **should** offer a way to use a client id from a registration made beforehand (Registration, "Pre-registration"). Decision 3 leaves this out for now.
- **What a client document must hold.** At least `client_id`, `client_name` and `redirect_uris`. It is served over `https` at an address with a path, and its `client_id` **must** be exactly that address (Registration, "Implementation Requirements"). It **must not** hold a client secret or name a method that uses a shared secret (client document text 00, 4.1). A client that wants renewal tokens **should** list `refresh_token` in `grant_types` (Authorization, "Refresh Tokens").
- **What version 03 of that text adds** (the draft only). The document **should** give its methods as the list `token_endpoint_auth_methods_supported`, even if only `["none"]`; the single `token_endpoint_auth_method` is not recommended but may still be read, and with neither the server **must** assume `none` (5). The document **must** be served with a `200`, and the server **must not** follow a redirect to it (6).
- **Registration on the spot is deprecated** since 2026-07-28 and stays for servers that do not read client documents. A client **may** support it (Registration, "Dynamic Client Registration"). It can be removed in the first version released on or after 2027-07-28 ([deprecated features](https://modelcontextprotocol.io/specification/2026-07-28/deprecated)).
- **What it sends**, as JSON in a `POST` (RFC 7591, 3.1), for a client whose return address is an `https` address of a hosted web app:

  | Field | Value | Where it comes from |
  | --- | --- | --- |
  | `redirect_uris` | the return address, alone | **must** (RFC 7591, 2) |
  | `application_type` | `web` | the client **must** send a fitting one, and a web application served from a remote host **should** send `web` (Registration, "Application Type and Redirect URI Constraints") |
  | `token_endpoint_auth_method` | `none` | says "no client secret"; left out it means `client_secret_basic` (RFC 7591, 2) |
  | `grant_types` | `authorization_code`, `refresh_token` | `refresh_token` is a **should** (Authorization, "Refresh Tokens"); left out it means `authorization_code` only (RFC 7591, 2) |
  | `response_types` | `code` | the default when left out (RFC 7591, 2) |
  | `client_name` | the app's name | recommended (RFC 7591, 2) |

- **Its answer.** The sign-in server may replace any value that was sent, so the client can check the answer for what it got (RFC 7591, 3.2.1). A client that was given a secret has to authenticate with it, at a renewal too (RFC 6749, 6).
- **A refusal.** The client **must** be ready for a refusal over the return address and **should** show a meaningful error (Registration, "Application Type and Redirect URI Constraints").
- **Bound to its issuer.** A client id from registration on the spot **must** be kept with the `issuer` that gave it and **must not** be used at another; when the MCP server names another sign-in server, the client **must** register again. A client document's address works at every sign-in server (Registration, "Authorization Server Binding").

### PKCE

- The client **must** use PKCE, and **must** use the method `S256` when it can (Security, "Authorization Code Protection").
- When the description has no `code_challenge_methods_supported`, the client **must** refuse to go on, for both forms of description (same section).
- A description that lists methods without `S256` comes to the same. The specification has no sentence for that case, but a client that can do `S256` **must** use it (OAuth 2.1, 4.1.1), so there is nothing left to go on with.
- The verifier is 43 to 128 characters; 32 random bytes in base64url are recommended (OAuth 2.1, 4.1.1).

### The sign-in address

- `authorization_endpoint` may already have a query, which **must** be kept when parameters are added; no parameter of OAuth 2.1 may be in it twice (OAuth 2.1, 3.1).
- The client **must** refuse a sign-in address that is not `https`, `http` to the own machine during development excepted (Best practices, "OAuth Authorization URL Validation").
- The client **should** send a `state` and drop a return whose `state` differs (Security, "Open Redirection").

### The `resource` parameter

- It **must** be in the authorization request and in token requests, whether or not the sign-in server supports it (Authorization, "Resource Parameter Implementation"). A renewal is a token request too (RFC 8707, 2.2).
- Its value **must** be the canonical address of the MCP server: absolute, with a scheme and without a fragment, in the usual form with scheme and host in lower case. The client **should** give the most specific address it can, and **should** leave out a trailing slash unless the slash means something to that server (Authorization, "Canonical Server URI"). It **should not** have a query, though one is allowed where it is needed (RFC 8707, 2).
- For a connection this is its address exactly as it stands, path included, for example `https://mcp.linear.app/mcp`. Where the `401` named the description, the check above has already shown it identical to the description's `resource`.
- Not stated: which of the two to send where the description was found at the second well-known address, and its `resource` is the host alone.

### The issuer check on the browser's return

- Before the browser leaves, the client **must** record the `issuer` of the description it validated, together with the PKCE verifier and the `state` (Authorization, "Authorization Response Validation").
- Before the one-time code goes to any token address, the client **must** apply this table (same section):

  | `authorization_response_iss_parameter_supported` in the description | `iss` in the return | The client |
  | --- | --- | --- |
  | `true` | present | compares it with the recorded issuer |
  | `true` | absent | rejects the return |
  | `false` or absent | present | compares it with the recorded issuer |
  | `false` or absent | absent | goes on |

- The comparison is of the plain strings after form-decoding. The client **must not** first change upper or lower case, a default port, a trailing slash or percent-encoding (same section).
- The check holds for a return with an error too: when the issuer differs, the client **must not** act on or show `error`, `error_description` or `error_uri` (same section).

### Scopes

- At first the client **should** ask for the `scope` of the `401`'s `WWW-Authenticate`. Without one, it **should** ask for all `scopes_supported` of the **protected resource description**; without that too, it leaves `scope` out (Authorization, "Scope Selection Strategy").
- The client **must not** assume that the `401`'s scopes and `scopes_supported` are related in any way (same section).
- The client **may** add `offline_access` when the **sign-in server's** description lists it in `scopes_supported` (Authorization, "Refresh Tokens").
- After a `403` with `insufficient_scope`, a client that acts for a user **should** sign in again with more scopes (Authorization, "Step-Up Authorization Flow"). The feature leaves this out.
- Not stated: whether to add `offline_access` when `scope` would otherwise be left out.

### Tokens and renewal

- The client **must not** assume it gets a renewal token (Authorization, "Refresh Tokens").
- It **must** keep one confidential, in transit and in storage (same section).
- When a renewal's answer holds a new renewal token, the client **must** discard the old one and use the new one (OAuth 2.1, 4.3.2; RFC 6749, 6). When it holds none, the old one stays: that follows from "may issue a new one" there, and no sentence says it.
- For a client without a secret, the sign-in server **must** replace the renewal token (Security, "Token Theft"). With replacement, each renewal ends the token before it, and using an ended one makes the server revoke the active one as well (OAuth 2.1, 4.3.1).
- A client without a secret **must** send its `client_id` when it swaps the code (OAuth 2.1, 4.1.3). A server uses it to identify such a client at a renewal (OAuth 2.1, 3.2.2 and 4.3.1).
- `expires_in` is only recommended, and a token may end sooner than it says. The size of a token is not limited (OAuth 2.1, 3.2.3).
- The client **must not** use a token whose `token_type` it does not know (RFC 6749, 7.1). The gateway knows only `Bearer`, compared without regard to case (OAuth 2.1, 3.2.3).

### Redirects

- The specification has no rule on following a redirect of the client's own requests: to the MCP server, for either description, to register, or for a token. So it demands of no client that it follows one.
- Both descriptions are answered with a `200` when they are there (RFC 9728, 3.2; RFC 8414, 3.2).
- A client that does follow redirects **should** hold each target to the same rules on `https` and private addresses, and may consider following none (Best practices, "Server-Side Request Forgery (SSRF)").
- The client **should** keep its requests away from internal addresses (RFC 9728, 7.7). Every address of a sign-in server **must** be `https` (Security, "Communication Security").

## Three real servers

Checked on **2026-12-22**, 15:03 UTC, from a run's container, without an account. Nothing was registered and nothing signed in to. Every value comes from the server's own `401` or public description.

| | Linear | Notion | Sentry |
| --- | --- | --- | --- |
| Address | `https://mcp.linear.app/mcp` | `https://mcp.notion.com/mcp` | `https://mcp.sentry.dev/mcp` |
| Protected resource description, as the `401` names it | `https://mcp.linear.app/.well-known/oauth-protected-resource/mcp` | `https://mcp.notion.com/.well-known/oauth-protected-resource/mcp` | `https://mcp.sentry.dev/.well-known/oauth-protected-resource/mcp` |
| Its `resource` | identical to the address | identical to the address | identical to the address |
| Sign-in server | `https://mcp.linear.app` | `https://mcp.notion.com` | `https://mcp.sentry.dev` |
| OAuth form of its description | yes, `issuer` identical | yes, `issuer` identical | yes, `issuer` identical |
| OpenID Connect form | yes, `issuer` identical | `404` | `404` |
| Reads client documents | yes | yes | yes |
| Registers on the spot | yes | yes | yes |
| Lists `none`, so a client without a secret | yes | yes | yes |
| PKCE methods | `S256` | `S256` | `S256` |
| Promises `iss` on the return | yes | yes | yes |
| `scope` in the `401` | `read write` | `default` | none |
| `scopes_supported`, protected resource | `read`, `write` | `default` | nine, among them `project:write`, `team:write`, `event:write` and `alerts:write` |
| `scopes_supported`, sign-in server | also `openid`, `email` | also `ema_issuer:manage` | the same nine |
| Lists `offline_access` | no | no | no |
| Lists the grant `refresh_token` | yes | yes | yes |
| Redirects at the addresses above | none | none | none |
| Departs from the specification | nothing found | with a trailing slash, see below | no `scope` in the `401`, which is a **should**; with a trailing slash, see below |

- **A trailing slash.** Asked at `/mcp/`, all three answer `401`. Notion and Sentry then name the description of `/mcp`, whose `resource` is not identical to the address asked, so a client must not use it. Linear names a description for `/mcp/` itself. A connection to Notion or Sentry therefore has to be typed without the slash.
- **A second description at Sentry.** `https://mcp.sentry.dev/.well-known/oauth-authorization-server/mcp` describes another issuer, `https://mcp.sentry.dev/mcp`, which the protected resource description does not name. Its `authorization_endpoint` already has a query with a `resource`.

**Not verified**, as it needs a registration or a sign-in:

- what registration on the spot answers, and whether it gives a secret although `none` was asked for;
- whether `iss` really comes back;
- whether a renewal token is given and replaced at renewal, and how long an access token lasts;
- how large the tokens are;
- whether the registration, sign-in or token addresses redirect.

Willem's own sign-in, once the last ticket is merged, is the first proof of these.
