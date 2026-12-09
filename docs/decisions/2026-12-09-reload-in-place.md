# Decision 2026-12-09-reload-in-place

- **Status:** Accepted
- **Date:** 2026-12-09
- **Source:** CLR-415, written for Willem; the groups below as the code showed them, by Claude. Supersedes 2026-11-24-rolling-reload (in archive/), where every loop drained on any change.

## Decision

1. **Only a loop that needs a fresh one drains.** That is a project whose `url`, `key`, `workspace`, local id (a rename), `repository` or `forge` changed, whose runner token or git token changed, that cannot be built again, or that the config no longer has. These values are held by the loop, its client to the app and its workspace, whose lock guards the project's one bare clone. Such a loop drains as before: it takes no new job, ends once nothing is in flight, and then starts again with the newest config. A runner update still drains every loop.
2. **Every other loop gets the new config in place.** The daemon builds the project again from the new config and keys, as a new version that shares the loop's state and workspace (`run.Project.Renew`). The loop takes it at its next poll. A run or upkeep pass keeps the version it started with until it ends, so it holds no field another goroutine writes.
3. **Applied at the next poll, also next to runs in flight:**
   - `max_parallel_runs`, runner-wide and per project, and the poll's `max_parallel`. A higher value offers its new slots at the next poll. A lower one stops no run, and offers a slot again only once the runs in flight are below it.
   - `keep_sessions_for` and `min_free_disk` for tidying; the host policy in the report; a provider's `max_agents` and `lookahead` for the places a poll offers; a provider's `free` in the report.
4. **Applied at once, as before:** the Claude and Codex usage limits, `web` and `web_port`, `pinned`, the provider list for model listings, and `transcript_days` and `transcript_max_size` for the hourly sweep.
5. **Taken by new runs only.** A run in flight keeps the value it started with:
   - `memory`. The run reserved it in the budget at its start. A changed setting drops the measured run size, so the next offer reserves the new one.
   - `openai_base_url`, `gemini_vertex`, a provider's `base_url`, and the model keys and sign-ins. They are held by the run's agent clients.
   - `allow_hosts` and `host_policy` for the run's containers and the hosts approved in Cinderline. CLR-415 had them for runs in flight too, but they live in the run's environment, which a run in flight keeps. A tightened policy holds from the next run, as it did with the drain.
   - `allow_skills`, `extra_repositories`, `transcript_days` = 0 (a run's transcript removed at its end), the other projects for linked code, and `max_agents` for a run's own turns.
6. `cinderline status` and the page say "takes the new config when its runs have finished" only for a project whose loop drains. `cinderline parallel set` no longer says "once its runs in flight have finished".

## Reason

Every change stalled every project. On 2026-12-10, after `max_parallel_runs` was raised, project CL kept running one issue at a time with 16 GiB of the budget free. Most settings are read only when a run, a poll or a housekeeping pass starts, so a loop need not wait for its runs. A run's agent clients and environment carry its endpoints, keys, memory limit and allowlist. Taking a snapshot at its start (the version it started with) keeps a run's session on one endpoint and key, and leaves no shared field written while a run reads it.
