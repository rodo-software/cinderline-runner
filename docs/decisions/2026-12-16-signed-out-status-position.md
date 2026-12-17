# Decision 2026-12-16-signed-out-status-position

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, answer A on the audit CLR-455's finding 15, as proposed; built in CLR-473.

## Decision

1. **`signed_out` reads the provider's 401 or 403 only where the client puts the status**, in the exact form the pinned version's output shows: for Codex its `unexpected status 401/403 ...` error form; for Antigravity CLI the `Error 401,` / `Error 403,` its executor's error text names. A bare 401 or 403 or a refusal word (`forbidden`, `unauthorized`, `permission_denied` and the like) elsewhere in an error message is no refusal.
2. **In `parseCodex`, a `turn.completed` clears `SignedOut`**: a turn that completed was not refused, so an `error` event Codex retried past does not end the run as a dead credential. Antigravity CLI needs no clearing: its one result event ends the turn.
3. **The accepted price**: a real refusal worded in a way the narrower match does not know is reported as a plain failure and retried, not as signed out.

## Reason

Audit CLR-455 finding 15: the shared `authRefused` matched any error text holding a bare 401/403 or a refusal word, `parseCodex` applied it to every retriable `error` event and nothing cleared it at a later `turn.completed`. A rate-limit message such as `... Limit 30000, Used 29800, Requested 403. Please try again in 1.2s` — which Codex retries and completes past — made the runner report `signed_out`, an outcome ranked above usage limit, turn limit, time limit and out of memory: the app ended the run without a retry and called the credential dead, with the output tail left out. The signed-out decision is about a real HTTP 401 or 403, not a number or word elsewhere in a message. No real wrong `signed_out` was seen during the audit; this was read from the code.
