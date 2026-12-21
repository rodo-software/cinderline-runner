# Decision 2026-12-21-setup-window

- **Status:** Accepted
- **Date:** 2026-12-21
- **Source:** Willem's four answers on CL-943 (the spec is the feature "Setup windows: add a project to a runner from the app" in CL; the runner's part is the feature of the same name in CLR). App decision 2026-12-21-setup-windows, and the setup request in CL-948. Built from CLR-485 on: CLR-485 the code, the asking and the ending; CLR-486 adding the project a window sends; CLR-487 the page; CLR-488 the 24-hour code a new runner offers.
- **Amends:**
  - Point 1 of [2026-12-20-connection-credentials](2026-12-20-connection-credentials.md). A git token and a runner token may also reach the runner from the app, but only through a setup window and only for the project it adds (CLR-486). Model keys still never pass through the server.
  - [2026-11-26-local-web-page](2026-11-26-local-web-page.md), "the hosted app shows runners read-only and does not control them". The app reaches a runner beyond its projects only through a setup window, which a person opened on the runner, and only for what the window carries.
  - [2026-12-08-runner-owns-repository](2026-12-08-runner-owns-repository.md). For a project added through a setup window, the repository is typed in the app and handed to the runner, which keeps it in `config.json` as if it had been typed there. The app keeps no copy. Every other project's repository is still typed on the runner only.

## Willem's answers on CL-943

1. **A: the git token may pass through the app**, but only for a project added through a setup window. It is handed over the way a connection's credential is and is never stored by the app. The reason: the person who wants this is at the app, often not at the runner. The threat is the same one already accepted for connections. The window limits it to the hours the runner's owner chose. Anyone who wants no git token to pass the server keeps adding projects on the runner.
2. **A: only "add a project" goes through a setup window** in this feature. It proves the whole path: code, window, hand-over, report. The request carries a list of items, each with a kind, so a later kind needs no new request.
3. **B: every admin of the workspace may use an open setup window**, just as every admin may create a project.
4. **A: the names are "setup code" and "setup window"**. The runner keeps them apart from "Setup", the page's steps for a new user.

## Decision

What the runner does:

1. **The code.** A person makes one with `cinderline setup-code 1|24`. The validity is 1 or 24 hours; any other number is refused. The code is `cls_` followed by 64 lower-case hex characters (32 random bytes), the form the app accepts. The command asks for the app's address, checked as `add` checks it, and offers the first project's address when there is one. It prints the code once, followed by when the code ends, what it opens and where to enter it (Cinderline → Runners → "Enter a setup code"). When the daemon is not running, it adds that nothing asks the app until the daemon runs. The code is never a command argument. All of this lives in `internal/manage` (`MakeSetupCode`, `StoredSetupCode`, `ForgetSetupCode`, `CloseSetupCode`) so the page calls the same functions.
2. **Where the code is kept.** In the keychain, or in the fallback file (mode 0600), as the runner's own secret of kind `setup-code`. One JSON value holds the code, the address and the end, so none of them changes without the others. The code is registered with the redactor whenever it is made or read. It is never written to `config.json`, a log line, a transcript or the status. `uninstall` deletes it.
3. **One window at a time.** A new code ends the earlier one, and the command says so before it asks anything. Ending means the old code is forgotten and the app gets one best-effort request with `closing: true`, sent before the new code is stored. No request after that carries the old code.
4. **The asking.** While a code exists and its end has not passed, the daemon sends `POST <address>/api/runner/v2/setup` once per interval. The code is the bearer token, `expires_at` is the code's end, and the request carries no instance id. The daemon asks even when the runner has no project. It reads the stored code at every interval, so it picks up a new or closed code without a restart.
5. **The ending.** The daemon stops asking and the code is forgotten in three cases:
   - the end passes by the runner's own clock;
   - a person closes the window with `cinderline setup-code close`, which forgets the code and then sends one last request with `closing: true`, best effort;
   - the app answers `closed`.

   No answer extends the end. No request is sent past it, not even one held back by a `Retry-After`.
6. **The answers.**
   - `waiting`: the code has not been entered yet.
   - `open`: an admin entered the code. The workspace's name is kept for `status` and the page. Items are left alone until CLR-486.
   - A `404` means this Cinderline does not know setup codes. The runner logs that once per code, shows it in `status`, and keeps the window, as an app update may bring setup codes.
   - Any other failure is logged at Warn, as a failed poll is, and retried at the next interval.
7. **The status.** `cinderline status` names an open setup window: the address; waiting, or open for which workspace; and until when. The page reads the same `setup` field of the daemon's status (CLR-487).

What the runner never does through a setup window:

- It never opens, keeps open or extends a window on its own, and never asks with a code past its end or after a close.
- It changes no allowlist, host policy, allowed skill package, extra repository, model key, sign-in or existing project. Those stay on the runner as its defence against a taken-over app. In this feature only adding a project comes through a window (CLR-486), and nothing in CLR-485 acts on an item.
- It never shows the code again after it is made, and sends it to no address other than the one it was made for.

## Assumptions

These are not Willem's decisions; each can be vetoed.

- **Interval.** The daemon asks every 30 seconds, the poll's interval while the app sends no `poll_after`. The setup answer carries no `poll_after`, and the window's runner is not tied to any one project's interval. Because the daemon reads the code at that interval too, a new code shows in `status` within 30 seconds.
- **Hours as an argument.** The hours are the command's argument (`setup-code 1` or `setup-code 24`), and the address is asked on stdin, as `add` asks it.
- **The earlier code is closed.** A replaced code gets the same best-effort `closing` request as a closed one, sent before the new code is stored, so the app does not show a window whose runner no longer asks.
- **The offered address.** When projects are at several addresses, the offer is the first project's.
- **A code the runner did not write.** An entry that does not read as a setup code is deleted rather than sent.

## Reason

The code is made on the runner, so getting into the app is never enough to reach a runner: someone at the machine must have opened a window, and the reach ends when the window does. The runner keeps the clock and forgets the code itself, so an app that answers wrongly, or not at all, cannot keep a window open.
