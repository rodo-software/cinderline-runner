# Decision 2026-12-24-extra-copy-per-run

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem, on CLR-587 (audit CLR-556, round 2, finding 25): "A: as proposed". Built in CLR-587.

## Decision

1. **Each run gets its own copy of the extra and the linked repositories**, in the volumes `cinderline-<KEY>-extra-<REF>` and `cinderline-<KEY>-linked-<REF>`, made new and filled while the run prepares, and mounted read-only in that run's agent containers only. No other run writes to them.
2. **The copy goes with its run**, however the run ends: finished, stopped, failed, or never past its prepare. A paused or kept session's next run fetches its own.
3. **At start, the runner removes the copies a crash left**, together with the volumes `cinderline-<KEY>-extra` and `-linked` that all runs of a project shared before. That is the clean-up of stale containers and networks, before the project's first run starts, so no run in progress has one. Removing or renaming a project removes them by their project label, as its other volumes.
4. **No shared download cache**, unless the download time turns out to be a real problem.

## Reason

One volume per project was refreshed by every run that started, also while another run read it. A failed fetch deleted a repository under a working agent, a repository removed from the settings was deleted under it, and a refresh replaced files while they were read. That broke point 5 of 2026-12-09-reload-in-place: a run in flight keeps the values it started with. The cost is extra disk space and some download time per run.

## Assumptions, open to Willem's veto

- A volume is made only when there is something to fetch, and mounted only when something was fetched. So a run without links has no empty `/linked`, and a leftover that cannot be removed is never read.
- Everything a run removes at its end shares the 30 seconds a Project Manager run had for its clone (CLR-581). A copy that is not removed in that time is logged and goes at the runner's next start, or at the issue's next run that fetches.
