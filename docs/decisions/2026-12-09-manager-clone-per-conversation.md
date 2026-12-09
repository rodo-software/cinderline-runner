# Decision 2026-12-09-manager-clone-per-conversation

- **Status:** Accepted
- **Date:** 2026-12-09
- **Source:** Willem, CLR-411, option A of three ("A: per conversation"); proposed by Claude. Amends CLR-194's "a fresh clone of the base removed at its end".

## Decision

1. **One kept clone per conversation.** A Project Manager conversation is its own issue, so its clone stays at `/runs/<REF>`. At the end of a manager run the clone is kept while the manager's note keeps a session; without such a note it is removed as before, because tidy would take a clone without a manager note for a team's and push what it holds. The attachments folder and the compose volumes still go at every run's end.
2. **Refreshed in place.** The next run of the same conversation fetches as before and then, in one container, brings the clone to the start a fresh clone would have (`origin/<branch>` if the remote has it, else `origin/<base>`). It removes untracked and ignored files and deletes every other branch, every tag and the stash (`Workspace.Refresh`). A clone that is missing, is not a git repository or fails to refresh for any reason is replaced by a fresh one, as before.
3. **Only the clone's own folder.** The refresh container runs as the agent's user, without token or network. It mounts only the clone's own folder of the runs volume, as an agent's container does, so config an agent wrote in the clone cannot reach another issue's clone.
4. **Tidy deletes it** with the manager's note, as it deletes other clones (drop, expire, pruned), and never pushes it (CLR-194).
5. **No contract change.**

Rejected: one manager clone per project at a fixed folder (B). Every question would get faster, but the folder is no issue REF: held reporting, tidy, recovery and `cinderline remove` would each have to skip it, and one conversation's tidy must not delete a clone another's run is using.

## Reason

A Project Manager answer should come fast. On Docker Desktop for macOS each container start costs 0.3 to 1 s. A fresh clone starts six containers before the agent's turn (two for the fetch, four for the clone), and a refresh starts three. A conversation's first run pays one more, for the refresh that finds no clone. The manager's clone is only read, so it may be kept and refreshed.
