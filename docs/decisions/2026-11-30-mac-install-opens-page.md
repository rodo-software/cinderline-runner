# Decision 2026-11-30-mac-install-opens-page

- **Status:** Accepted
- **Date:** 2026-11-30
- **Source:** Willem on CLR-327, question 1, answer A (feature "First-run setup on macOS"); built in CLR-330.

## Decision

1. On macOS, the install line installs the service and opens the page: after the binary and the PATH line, `install.sh` runs the installed binary by its full path with `service install`, waits up to 10 seconds for `status` to answer, then runs `web`, which prints the page's address with its token and opens the browser. It ends with where it installed the binary, that the page opened, that a new terminal knows the `cinderline` command, and the provenance hint.
2. When `service install` fails or the runner does not answer in time, the script prints the command to type and still exits 0, with the binary installed.
3. Not under `update`: with `CINDERLINE_INSTALL_DIR` set, the script leaves the service and the browser alone. Linux and `install.ps1` are unchanged. There is no opt-out variable.
4. `cinderline service install` on a machine where the service is already installed is not an error: it starts the service unless it runs, and says so. So a second install line ends like the first.
5. "Works everywhere" means every terminal opened after the install (an assumption of the spec): the PATH stays as decision 2026-11-11-install-path has it, and the terminal that ran the line does not get `cinderline` on its PATH.

## Reason

After the install line a new user still had to open a new terminal, run `cinderline service install` and run `cinderline web`. Willem's spec: one paste, `cinderline` on the PATH, and the web page opens at once.
