# Decision 2026-12-25-run-history-by-project-id

- **Status:** Accepted
- **Date:** 2026-12-24, recorded 2026-12-25
- **Source:** Willem, answer "A: as proposed" on finding 18 of audit CLR-597 (CLR-617).

## Decision

1. **A run's transcript is stored under the project's `id`**, not its key: `transcripts/<id>/<issue>/<run>/`. The sweep, the page, its links, the debug MCP tools and a run's live CPU and memory find it by that `id`.
2. **The page and the tools show the project's label** (`<workspace>-<KEY>`, or the key alone in workspace `default`). A folder of no project in the config shows its own name.
3. **Old history moves once.** At the first start with this change, a folder named by a key moves to the `id` of the one project in the config with that key. When several projects have the key, it is not clear whose history it is, and the folder stays. A failed move is logged, does not stop the start and is not tried again.
4. **A folder of no project by `id`** is shown and removed by the runner-wide `transcript_days` and by size, as a removed project's history is.

## Reason

Two workspaces can both have a project `CLR` on one runner. By key, the sweep took the `transcript_days` of the first one for both, so a 0 there also removed the other's history, and the page showed their runs of one issue number as one issue. Volumes, secrets and attachments already went by `id`.

## How

- The file `.by-project-id` in `transcripts/` marks the move as done. Without it a later start would give the history of a removed project whose `id` was `CLR` to another project with the key `CLR`.
- `rename` gives the project a new `id` and does not move its history, as before: the old runs stay under the old name, as a removed project's.
- `cinderline transcripts --project` takes the key, with `-url` and `-workspace` where two projects share it, as every command does.

## Known limits

- When one of two projects with a key is in workspace `default`, its `id` is that key, so the old folder that stays counts as its history.
- The runner's log still names a project by its key, so `get_log` for one of two projects with one key gives both projects' lines.
