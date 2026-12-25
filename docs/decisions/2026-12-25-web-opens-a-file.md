# Decision 2026-12-25-web-opens-a-file

- **Status:** Accepted
- **Date:** 2026-12-25 (Willem decided on 2026-12-24)
- **Source:** Willem, on CLR-597 (audit, finding 9): "A: as proposed". Built in CLR-616.
- **Changes:** 2026-11-26-local-web-page, where `GET /?token=…` redirects to `/`.

## Decision

1. **`cinderline web` opens a file, not the address.** The file is a small HTML page in the state folder, `0600`, with a new name each time, that sends the browser on to the address with the token. The same on Linux, macOS and Windows. The command still prints the address.
2. **The file is removed shortly after,** and any that was left at the next `cinderline web`.
3. **A browser that cannot read the file does not open the page by itself,** such as a Snap or Flatpak one on Linux. Willem accepts that: the printed address works, and the output says so.
4. **The answer to the right token is a small page of our own that goes on to `/`,** not a redirect. The cookie stays `SameSite=Strict`.

## Reason

- The address was an argument of `xdg-open` or `open` and of the browser. Every user of the machine can read the arguments of running programs, and the token is the lock against exactly those users.
- With the redirect, the page answered `401` when a local file started the navigation: the browser counts the whole chain as coming from another site and keeps the `Strict` cookie back. Tested on 2026-12-25 on Linux in Chromium 161, Firefox 162, Firefox ESR 153 and WebKit 27.2: `401` with the redirect, signed in with the page of our own.

## Assumptions, open to Willem's veto

- The runner removes the file when the page is reached with the right token, so the command ends at once. Otherwise the command waits 15 seconds, removes the file itself and says to open the printed address.
- The page of our own sends no referrer, because the next page's scripts could read the token from it.

## Known limits

- Ctrl-C while the command waits leaves the file, until the page is opened or the next `cinderline web`. It is as private as `web-token` next to it.
- The system opens the file with its program for HTML files. Where that is an editor and not the browser, the page does not open by itself.
- Not tested on macOS and Windows.
