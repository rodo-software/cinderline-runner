# Decision 2026-12-22-keychain-delete-errors

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-505, answer A. Built in CLR-505.

## Decision

`Secrets.Delete` returns the keychain's error, except in two cases:

- the keychain does not hold the secret;
- the machine has no keychain to ask: Linux without a D-Bus session, or without a Secret Service on it.

The copy in the fallback file is removed in every case.

`github.com/godbus/dbus/v5` becomes a direct dependency, to tell a missing keychain from a failing one. go-keyring already brings it in, so nothing new is downloaded.

## Reason

The error was dropped, so a locked keychain gave "deleted" and "closed" while the secret was still there.

Returning every error but "not found", as CLR-505 first proposed, was rejected. On a Linux server every keychain delete fails, although its secrets are in the file: `uninstall` would stop halfway, and a provider without a key could not be added.

Returning the error only when the secret can still be read was rejected too: a locked keychain cannot be read either, so the main case would stay hidden.
