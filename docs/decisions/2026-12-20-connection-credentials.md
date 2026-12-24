# Decision 2026-12-20-connection-credentials

- **Status:** Accepted
- **Date:** 2026-12-20
- **Source:** Willem, Q5 of the app's feature "MCP jobs: connections, role-led runs and projects without a repository", decided in CL-863; the contract in CL-874 (app decision 2026-12-19-connections); built in CLR-477.
- **Amended by:** app decision 2026-12-24-quiet-projects-poll-slowly (CLR-596), for the two minutes of point 1: the app forgets an unconfirmed hand-over after five.

## Decision

1. **A connection's credential may come from the app.** A person types it in the app; the app hands it to the project's active runner in a poll's answer (`mcp_server_credentials`: a hand-over id, the connection's name, `url`, `header` and the value) and keeps no copy: it forgets the hand-over once the runner's next report names its id in `mcp_server_credentials_stored`, or after two minutes. This is the decision 2026-11-11-runners-in-the-app left to Willem ("it would move secrets through the server"), made for this one secret only. Git tokens, runner tokens and model keys still never pass through the server, and the app still controls nothing else of a runner.
2. **Where it is kept.** In the OS keychain (or the fallback file), as a secret of its project of the kind `connection:NAME`, one per connection name. The entry holds the value **together with the `url` and `header` it arrived with**, as one JSON value, so neither changes without the other. The value is registered with the redactor as it arrives and whenever it is read. It is never written to `config.json`, a log line, a transcript or anything sent to the app.
3. **The address rule.** A credential is served only for the exact `url` and `header` it was stored with: `secrets.ConnectionCredential` returns it only for that address, and every other is "not found". When the project block, or later a job, names another address for that name, the runner holds no credential for it and neither uses nor sends the old one. Only a new credential, typed for the new address, serves it. So someone who controls the app cannot redirect a credential stored before to a server of their own.
4. **The list.** The loop keeps the project block's `mcp_servers` (names a connection name may be, each once, at most 20) and saves them in the project's `connections` in `config.json` when they change: the names `secrets.Kinds` gives `remove`, `rename` and `uninstall`, and the address `key set` binds to. It deletes what is stored for a name the block no longer lists, or now lists with `credential` false. A hand-over is stored only for a connection the same block lists with `credential` true; any other is neither stored nor confirmed, and expires in the app.
5. **The report.** Every report sends `mcp_servers`, even empty, so the app knows the runner speaks connections: the connections of the last block the runner can serve, those listed without a credential and those whose credential is stored at the listed address. `mcp_server_credentials_stored` names the hand-overs the last answer stored; one that arrives again is confirmed again and not stored again (the process keeps the ids it stored).
6. **By hand.** `cinderline key set connection:NAME --project KEY` and the project's page set the credential, read from stdin (hidden on a terminal) or a password field, bound to the address the app's project block listed last; both refuse while the app lists no connection of that name, or lists it without a credential, the CLI before asking for the value. `key delete` and the page's Delete remove it whatever the app lists. The page and `key list` show only whether it is set at the listed address, never a value.

## Reason

Willem wants work done through an MCP server queued like tickets, and the person who adds the connection is in the app, not at the runner's machine. The app keeping no credential means a leak of the hosted database exposes no keys to clients' systems. The app's own form keeps an address from changing without a new credential, but only the runner can hold that rule against someone who controls the app: binding the credential to its address in the keychain entry itself is what makes a changed `url` or `header` worthless to them.

## What someone who controls the app can do

Read a credential typed into the app while they control it, and make agents use a connection through prompts. They cannot read a credential stored before, nor move it to another address: the runner sends no credential to the app, and serves one only at the address it arrived with.

## Left for later

Giving a run its connections and the gateway's configuration (runner 4); OAuth sign-in. A value whose entry, with its address, is over the 2,560 bytes every keychain takes is refused and logged, not stored; the contract allows 4,000.
