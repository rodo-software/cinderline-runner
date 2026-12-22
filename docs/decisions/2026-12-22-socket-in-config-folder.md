# Decision 2026-12-22-socket-in-config-folder

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-523, option A of the question where the daemon's socket goes and what happens during the update that moves it.

## Decision

1. The daemon's socket is `sock` in the config folder (`~/Library/Application Support/cinderline/sock`, `~/.config/cinderline/sock`), beside `config.json`. It no longer follows `TMPDIR` or `XDG_RUNTIME_DIR`. The check on its length (103 bytes) stays.
2. When nothing answers there, the CLI tries the path older runners used, and `cinderline run` refuses to start while a daemon answers on that old path. This is for the update only: a later release deletes it (`Paths.OldSocket` and its uses).
3. The daemon sets the socket's folder, now the config folder, to 0700 at each start, also when it already exists.

## Reason

1. The service and a shell can have another `TMPDIR` or `XDG_RUNTIME_DIR` (`nix develop`, `su -`, `sudo -iu`, cron). The CLI then took a running daemon for none, so `remove` deleted the containers and volumes of runs in flight, and `run` started a second daemon on the same config.
2. An update replaces the binary first and then waits for the runs in flight, so for that time the new CLI talks to the old daemon. Without the old path, every shell would have the problem of point 1. Until the old daemon has restarted, a shell with another environment still does not find it, as before.
3. The folder is the local API's only protection, and `os.MkdirAll` leaves the mode of an existing folder.

Not chosen: the config folder without the old path (B), and the socket in its old place with its path written to a file in the state folder (C), a file that can be out of date after a crash.
