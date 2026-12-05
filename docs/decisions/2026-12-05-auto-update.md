# Decision 2026-12-05-auto-update

- **Status:** Accepted; the latest-release check built in CLR-369, the setting in CLR-370, the update itself and the warnings in later issues of the feature "Runner auto-update"
- **Date:** 2026-12-05
- **Source:** Willem on CLR-368, where the feature was planned (answer 2A: on by default). It replaces "opt-in and off by default" of 2026-11-16-upgrade-required.

## Decision

1. **The runner finds its latest release itself** and reports it to Cinderline. It asks GitHub for the latest release of the repository `install.sh` downloads from, as the Update button installs it.
2. **On by default.** Auto-update is on for new and existing runners: `auto_update` in `config.json` is `"off"`, or absent for on, and turning it on removes the field again. A switch in Settings' Runner section and `cinderline auto-update on|off` turn it off and on, both through `internal/manage`; `cinderline auto-update` shows it. The daemon's status carries it.
3. **Only when nothing runs.** The runner updates only while no run is in flight, and after 24 hours of waiting as the Update button does.
4. **The web app marks a runner that is behind** on the Runners pages, and with a line on every page for the workspace's admins.
5. **When the web app warns.** A runner with auto-update on is warned about only once it is more than 48 hours behind, whatever the cause; a runner with auto-update off as soon as it is behind.

### Assumptions (not decided by Willem; veto them on the feature)

- The update trusts the release as the Update button does: the install script's download, without a signature check of its own.
- A `dev` build, or any version that is not digits and dots, has no release to compare with and does not update itself.
- Windows is untested, as the update's re-exec there (2026-11-28-update-restart).

## Reason

1. A runner that gets a `426` receives nothing from the app, so the app cannot tell it which release to install: the runner has to find it itself.
2. A runner left behind breaks once the app raises its minimum version, and a person notices only when its issues stop moving. On by default keeps runners current without anyone remembering to update; who wants to update by hand turns it off.
3. An update restarts the runner, and a restart cuts the runs in flight.
4. and 5. Admins need to see a runner that is behind before the app refuses it. With auto-update on, being behind for a while is normal (it waits for a quiet moment), so 48 hours keeps the warning for a runner that is stuck; with it off, nothing will catch up by itself, so the warning comes at once.
