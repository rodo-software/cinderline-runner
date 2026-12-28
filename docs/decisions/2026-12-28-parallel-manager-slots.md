# Decision 2026-12-28-parallel-manager-slots

- **Status:** Accepted. The points under Assumptions are open to Willem's veto.
- **Date:** 2026-12-28
- **Source:** Willem, on CL-1389: "I want max number of synchronous Project Managers to be a project setting, default 3." The app's record is 2026-12-28-parallel-project-managers (CL-1394); this is the runner's part, CLR-644. Amends point 3 of [2026-12-09-memory-reserved-at-start](2026-12-09-memory-reserved-at-start.md), where it speaks of one manager slot.

## Decision

1. **The runner has ten Project Manager slots per project,** the contract's limit, next to the workflow slots. Each run has its own slot, and each slot its own name in the memory budget and the model provider places.
2. **The app decides how many are used.** The project's setting and the memory budget are the limits; the runner has no setting of its own for it.
3. **Every poll sends `manager_slots`:** the free Project Manager slots, and no more than fit in the memory budget beside the workflow slots offered in the same poll. It is 0 while the runner drains, Docker is not fine, no client is detected yet or the start hold lasts. `manager_idle` is still sent, true when `manager_slots` is above 0.
4. **Each job of `manager_jobs` gets a slot of its own** and reserves its memory as it starts. The first that no longer fits is left for a later poll, with the ones after it. An answer without `manager_jobs` comes from an older app: its `manager_job` starts only while no Project Manager run is in flight.
5. **Turns stay.** When both kinds of slot are free, they take turns at going first. At the Project Manager's turn one of its runs is counted before the workflow slots, and the rest of its slots after them. So where one run fits, neither kind is shut out for good.
6. **The Project Manager's slots share one start hold,** as the workflow slots share theirs. A conversation that does not start holds back new Project Manager runs, no workflow run, and ends none that runs.

## Reason

A second conversation waited until the first one's run ended, also with plenty of free memory.

## Assumptions

- "Waits for memory" in the status keeps its rule (point 4 of 2026-12-09-memory-reserved-at-start): a free slot and no room for its run. As a Project Manager slot is nearly always free now, a project shows it whenever the budget is full, also when its workflow slot and one conversation both run.
- The daemon's status names the runs in `managers`, a list, in place of `manager`. Between an update's download and its restart, the new `cinderline status` does not show a Project Manager run of the old daemon, and `cinderline rename` does not refuse for it. Neither `rename` nor `remove` deletes anything before that daemon's loop has ended its runs.
