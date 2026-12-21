# Decision 2026-12-21-hang-up-is-a-clean-stop

- **Status:** Accepted
- **Date:** 2026-12-21
- **Source:** Willem on CL-944, answer B, for *A restarted runner reconnects without a false alarm* (app decision 2026-12-21-runner-restart-wait). Built in CLR-484.

## Decision

On Unix, `cinderline run` handles SIGHUP like SIGTERM. It interrupts runs in flight, lets the project loops end and waits for the leaving polls before closing the socket (decision 2026-12-05-one-active-runner, point 8). A broken pipe on stdout or stderr cannot cut that stop short.

If SIGHUP was ignored at start, `run` leaves it ignored so that `nohup cinderline run &` keeps running when the terminal closes.

## Reason

Closing the terminal used to end the process before it could free its runner tokens. An immediate restart could then stand by for two minutes and the app could warn about a second runner. The existing leaving poll frees the token as soon as the app receives it.
