# Decision 2026-12-27-follow-moved-workspace

- **Status:** Accepted
- **Date:** 2026-12-27
- **Source:** Willem, answer 3 on CL-1241 (2026-12-25): "B, but it must be a subdomain on cinderline.dev and the runner must verify on multiple public dns services that it actually exists and gets pointed at a legitimate server instance". Built in CLR-620. The app's side is app decision 2026-12-27-workspace-moves (CL-1258), with the refusal and the `/proof` request in [`openapi.yaml`](../runner-api/openapi.yaml).

## Decision

When the server refuses a project's runner token with `code: workspace_moved`, the runner follows the workspace to the address in `moved_to` by itself, once four checks are right, in this order:

1. **The address.** `https://`, the normal port, no user, path or query, and a name under `cinderline.dev`. The domain is fixed in the code: no setting and no server changes it.
2. **DNS.** The runner asks Cloudflare, Google and Quad9 for the name, over HTTPS. At least two must answer, all that answer must share at least one address, and one "the name does not exist" fails the check. Private and local addresses do not count.
3. **The connection.** The runner connects to one of those shared addresses, not to what this machine's own DNS says. The certificate must be valid for the name, and a redirect is refused.
4. **The proof.** The runner sends the id of its token and a random value, and the server answers with a proof only a server that has the token can make. The runner calculates it itself, with the host name it connected to, and compares in constant time.

The runner token goes to the new address only after all four. After a failed check nothing more is sent there. The project stays at the old address and tries again after 1 minute, then twice as long each time, up to once an hour. The page, `cinderline status` and the log say which check failed and why, and after a move from where to where.

## Reason

Nobody has to do anything on their own machine, and nobody can lure a runner and its token to another address: not the old server, nor someone who controls only the DNS, only a certificate or only the network of this machine.

## How, open to Willem's veto

- **One write.** A move changes `config.json` only: `url`, `moved` (from, to, when) and `stored_url`, the address the project was added with. Its keychain entries, session notes and outbox stay named by `stored_url`, as `id` keeps its name after a key rename; its volumes are named by `id` alone. So a crash leaves the old or the new address, never a mix, and the clone, the session, the sign-ins and the tokens are found either way. Rejected: copying each secret to a name with the new address, which is many writes over two stores, with a mix in between.
- **Runs in flight.** The refusal counts as "not delivered": the agent's turn ends first, its work is pushed, the session is kept as paused, and the report waits in the outbox. A new loop then delivers it to the new server.
- **The checks are per project.** Each project follows on its own poll, and other projects are not touched.
- **A restart tries at once**, as the time of the next try is in memory only.
- **Two servers that name each other** are not followed in a tight circle: at least a minute passes after a move before the next.
- **No proxy for the connection of check 3.** A proxy would look the name up itself, which is what the check prevents. The DNS services are asked through the machine's proxy, as every other request.
- **The DNS messages are written out in the code**, about 70 lines, not taken from `golang.org/x/net`, which would be a new dependency for this alone. The JSON form that Cloudflare and Google also have does not work at Quad9.
- **`503` while the workspace is being moved** needs nothing new: the runner already waits for `Retry-After` and asks again.

## Known limits

- A machine that reaches the internet only through a proxy cannot pass check 3, so its projects must be removed and added again at the new address.
- A project that runs a long turn when the workspace moves polls the new server only once that turn has ended.
- Files an agent left in `/outbox` just as the workspace moved are not attached to the issue ([2026-12-16-outbox-upload-retry](2026-12-16-outbox-upload-retry.md)).
- Linked projects are matched by their address, so a run that starts in the short time in which one of two linked projects has followed and the other has not goes on without the linked code.
- A runner older than this one refuses a `config.json` with `stored_url` or `moved`, as it does every field it does not know.
