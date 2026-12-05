# Decision 2026-12-05-one-active-runner

- **Status:** Accepted; built in CLR-374 and CLR-375 (point 7). The `leaving` poll on a clean stop follows in the next CLR issue.
- **Date:** 2026-12-05
- **Source:** Willem on CL-614 (the feature *One active runner per runner token*). The runner's side of app decision 2026-12-05-one-active-runner (CL-615), whose contract is copied to [`docs/runner-api/openapi.yaml`](../runner-api/openapi.yaml).

## Decision

1. **The instance id is per process.** The daemon makes a random id at each start (`crypto/rand`'s `rand.Text()`: 26 characters, 130 bits, within the contract's 8 to 64 of `A-Z a-z 0-9 _ -`), keeps it in memory only and sends it as `Cinderline-Runner-Instance` on every request of every project loop: the poll, `next`, attachments and the outbox's replays. One id for the whole process; never written to the config or the state folder, nor logged. The CLI's own requests (`add`, `key set`) send none.
2. **Standing by.** A poll answered `423` starts no run and no Review upkeep, the loop's next polls do no tidying, and the loop polls again after its last `poll_after`, with no growing back-off: the wait ends by itself once the other instance has been offline for two minutes. `cinderline status`, the page and the log say why in one text for both causes (another runner uses the project's runner token, or this runner's previous process stopped less than two minutes ago), that the runner takes over by itself, and that a new runner token set with `cinderline key set runner-token` moves the project here at once. It is not an error in the poll's report: the app takes no report from a refused instance. The first poll that is answered ends it.
3. **A refused `next`.** The first `next` of a run (`state` null) answered `423` drops the job, as a `409` does: nothing was claimed. A later one ends the run as when `next` does not answer: commit, push, the lead's session kept as `paused`, the report queued, without the retries an unanswered `next` gets. A `423` on an outbox replay is a request not delivered: it stays, with the ones after it.
4. **An attachment** answered `423` fails as any attachment that cannot be fetched.
5. **Told by the status only**, never by the message (app decision 2026-11-30-app-texts-as-data).
6. **Docker cleanup after an answered poll.** The removal of the containers and networks an earlier process left waits for the first answered poll, not the first poll sent, so an instance standing by never removes the active one's containers when the two share a Docker (a second OS user on Linux). Assumption made in CLR-374, not decided by Willem; veto it there.
7. **A token check answered `423`** (`add`, `key set runner-token` and the same forms on the page, told by the status as in 5) says that a runner that is online uses the token, that only one runner runs a project, and to create a new runner token in Cinderline to move the project here or to stop the other runner and try again after two minutes; `add` asks the token again, not the URL, and nothing is stored. As the CLI sends no instance id (1), this machine's own running runner is refused too, so the text names no other machine.

## Reason

1. An id per install is copied with a cloned VM, a copied home folder or state folder: the cases this guards against. A process makes its own.
2. A refused runner cannot do anything useful but wait, and the app frees the token after two minutes without a poll; a back-off would only delay the takeover. Both causes look alike to the app, so the runner names both.
3. A first `next` refused claims nothing, as a `409`; a later one leaves the run's work in the clone, which must be pushed and resumable as after an outage. The report queued is delivered once this instance is the active one again, and dropped there if the app refuses it.
6. Until CLR-374 the loop removed what an earlier process left before its first poll; a standing-by instance would then end the active one's runs, the harm the feature prevents.
