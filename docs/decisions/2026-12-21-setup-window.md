# Decision 2026-12-21-setup-window

- **Status:** Accepted
- **Date:** 2026-12-21
- **Source:** Willem's four answers on CL-943 (the spec is the feature "Setup windows: add a project to a runner from the app" in CL; the runner's part is the feature of the same name in CLR). App decision 2026-12-21-setup-windows, and the setup request in CL-948. Built from CLR-485 on: CLR-485 the code, the asking and the ending; CLR-486 adding the project a window sends; CLR-487 the page; CLR-488 the 24-hour code a new runner offers.
- **Amends:**
  - Point 1 of [2026-12-20-connection-credentials](2026-12-20-connection-credentials.md). A git token and a runner token may also reach the runner from the app, but only through a setup window and only for the project it adds (CLR-486). Model keys still never pass through the server.
  - [2026-11-26-local-web-page](2026-11-26-local-web-page.md), "the hosted app shows runners read-only and does not control them". The app reaches a runner beyond its projects only through a setup window, which a person opened on the runner, and only for what the window carries.
  - Points 2 and 3 of [2026-12-08-setup-without-project](2026-12-08-setup-without-project.md) (CLR-488). While the runner has no project, Done offers two ways to the first project side by side, "Add your first project" on Add project and "Continue in Cinderline" with a 24-hour setup code, and its finish button shows only once there is a project, as "Go to the Overview". Add project offers the setup code above its form. The code is the setup's second write besides a model key (point 1), made through the handler of point 9 below.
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

   No answer extends the end. No request is sent past it, not even one held back by a `Retry-After`; nor is one held back so sent once its code was closed or replaced (CLR-496).
6. **The answers.**
   - `waiting`: the code has not been entered yet.
   - `open`: an admin entered the code. The workspace's name is kept for `status` and the page, and the runner handles the answer's items (point 8).
   - A `404` means this Cinderline does not know setup codes. The runner logs that once per code, shows it in `status`, and keeps the window, as an app update may bring setup codes.
   - Any other failure is logged at Warn, as a failed poll is, and retried at the next interval.
7. **The status.** `cinderline status` names an open setup window: the address; waiting, or open for which workspace; and until when. The page reads the same `setup` field of the daemon's status (CLR-487).
8. **Items (CLR-486).** `add_project` is the one kind.
   - **Adding.** The daemon adds the project with `manage.AddProject`, the function `add` and the page call, at the window's address, from the item's runner token, `no_repository`, repository, forge (null: told from the host) and git token. No field of an item names an address, and a field the runner does not know is ignored. Every check `add` makes holds. A project added is served at once: the daemon reloads, as after `add`.
   - **Secrets.** Both tokens are registered with the redactor as the answer arrives, also for an item that is dropped or refused, and are stored where `add` stores them. They are in no log line, transcript, `config.json`, status or request body.
   - **Results.** Each request carries `results` for the items handled since a request last succeeded: `id` and `outcome`, `added` or `refused`, and with `refused` a `code` (decision 2026-12-01-runner-text-codes). No code takes values, so no word of the runner's, which could hold the repository, reaches the app:

     | Code | When |
     | --- | --- |
     | `already_added` | `add`'s check refuses the project: it is added, or another project already names its Docker volumes and secrets the same |
     | `repository_refused` | the repository is refused or missing, the git token is missing, or a repository or git token is given with `no_repository` |
     | `forge_refused` | the forge is not one config.json takes, or the repository cannot be on it, or one is given with `no_repository` |
     | `runner_token_refused` | the app rejects the runner token, it is missing, or the check fails otherwise |
     | `runner_token_in_use` | the app answers the token check `423` |
     | `storage_failed` | `config.json` or a token could not be stored; `add` undid what it stored |
     | `unknown_kind` | the item's kind is not one this runner knows; nothing changes |

     After a refusal nothing of the project is left in `config.json` or the secrets. A result is sent until a request carrying it succeeded, at most 50 per request.
   - **Once only.** The process keeps the id of each item it handled, with its result, as for a connection's hand-over, until a new code starts another window. An item that arrives again in the same window is not handled again; its result is sent again. In a new window it is handled again, because the contract does not say ids are unique across windows or instances: a project that is already there is then refused (CLR-513).
   - **Only inside the window.** An item is handled only while the code has not ended by the runner's clock: an answer that arrives after the end, and the items left when the end passes during the handling, are dropped. The token check of an item is cut off at the end too. The same holds once the code was closed or replaced: the runner reads the stored code again before each item, and after an item's token check before it stores anything, so nothing is added after a close, and what was added before it stays (CLR-496).
   - **What came through.** Each handled item is one line in the runner's log (kind, the item's project key, outcome and code, never a token) and an entry of the status's `setup.handled` for the life of the window, for the page (CLR-487).

9. **The page (CLR-487).** Settings, "Set up from Cinderline", does what `setup-code` does, through the same functions in `internal/manage` (decision 2026-11-26-local-web-page, one write path), behind the page's cookie, Host and origin checks.
   - **Making.** `POST /api/setup-code` takes `url` and `hours` (1 or 24; any other value, or a field it does not know, is refused with 400) and answers the code, its address and its end. That answer is the only one that holds the code: the page shows it once, with a Copy button, until the window it opened ends or is closed, and keeps it nowhere else. The address field offers the first project's address. While a window is open, the page asks first, saying that a new code ends it.
   - **Closing.** `DELETE /api/setup-code` is "Close now", after a plain confirmation: it closes as `setup-code close` does and answers whether a window was closed and whether the app could be told.
   - **Shown at once.** After the page makes or closes a code, the daemon reads the code at once instead of at the next interval, so the section shows the new window, or none, within a second. The window, its state, its end and `setup.handled` come from the status, as `status` shows them; each refusal's code has a sentence in the page's languages.
   - **The Overview** shows one line under "Needs you" while a window is open, with its end and a link to the section.
10. **A new runner offers a code (CLR-488).** Willem on CL-943: a new user can get a 24-hour code from the runner directly, and the interface must clearly offer it, so they can continue setting up their project in the web app.
   - **The setup's Done**, while the runner has no project, shows two ways side by side, equally easy to see: "Add your first project", to Add project, and "Continue in Cinderline", which asks the app's address and makes a 24-hour code. It shows the code once with its Copy button, its end and the steps in the app (Runners, "Enter a setup code", then create the project and add it to this runner), and says that for 24 hours the app may add projects to this runner and that the window can be closed at any time in Settings. Done's "Still missing" no longer lists the project: the two ways say it. With a project, Done's finish button is "Go to the Overview" and the two ways are gone.
   - **Add project** offers the same above its form, for whoever would rather type the repository and the git token in the app, with the choice of 1 or 24 hours, 24 at first on a runner without a project, 1 otherwise.
   - Both call the handlers of point 9 and store nothing new. While a window is open they show it, with its end and "Close now", instead of offering a second code. The Overview's Welcome keeps its one button to the setup.
   - **No window opens without a click.** A setup code is made only when a person asks for one: `setup-code 1|24`, or a click on the page's button. Nothing makes one by itself, not at install, at first start, on opening a page, or on any answer of the app.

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
- **A failed token check is `runner_token_refused` (CLR-486).** When the app cannot be reached or answers anything other than 401, 403 or 423 to the token check, the item is refused with `runner_token_refused`, whose sentence says to try again, rather than tried again later: the runner acts on each item once, and the app forgets the item after two minutes.
- **An item without a usable id (CLR-486).** An item whose id is empty or longer than 64 characters is logged and ignored, with no result: a result naming it would make the app refuse every request that carries it.
- **Results at the next interval (CLR-486).** The results go with the next interval's request, up to 30 seconds after the item was handled, not in a request of their own.

- **A link, not the code, to the app (CLR-487).** The page links to `<address>/runners`, the app's Runners page, where "Enter a setup code" is; the code is never in a URL, so it stays out of the browser's history and the app's logs.
- **The CLI's code still shows within 30 seconds (CLR-487).** Only the page wakes the daemon: `setup-code` may run with the daemon stopped, and the decision's interval is enough for `status`.
- **Shared on the page (CLR-488).** The code shown once, "Close now" and the offer are one set of functions in `app.js`, which Settings uses too, so Settings' steps after the code now also say to create the project and add it to this runner.
- **The Overview line does not count as a problem (CLR-487).** It is under "Needs you" so it is seen, but the headline's "All is well" stays: an open window is a choice, not a fault.

## Reason

The code is made on the runner, so getting into the app is never enough to reach a runner: someone at the machine must have opened a window, and the reach ends when the window does. The runner keeps the clock and forgets the code itself, so an app that answers wrongly, or not at all, cannot keep a window open.
