# Decision 2026-12-09-memory-reserved-at-start

- **Status:** Proposed; in force once Willem merges CLR-414
- **Date:** 2026-12-09
- **Source:** CLR-414, the third of the issue's three options ("the offer does not hold memory during the HTTP request and memory is taken when a job is started, with a job that no longer fits left for a later poll"), chosen by Claude as the issue asked ("pick what the code supports best"). Amends points 9, 11 and 13 of 2026-11-24-agent-memory-limit; its rule that two projects never start runs on the same memory stays.

## Decision

1. **A poll holds no memory.** A poll offers a slot (`idle`, `manager_idle`) only while its run fits next to the runs going: as many team slots as runs of the project's size fit in what the budget has left, one when nothing is held (a run larger than the budget runs alone). It reserves nothing for the offer.
2. **A run reserves its memory as its job starts.** The reservation is taken when the answer's job starts in its slot, and held to the run's end, as before. A job whose run no longer fits then (another project's run started since the poll) is left for a later poll: it is not started, claims nothing (2026-11-16-runner-protocol-v2), reports no error and sets no start hold. Once one job of an answer is left, the answer's later team jobs are too: every run of a project takes the same memory.
3. *(Amended by [2026-12-28-parallel-manager-slots](2026-12-28-parallel-manager-slots.md): there are several manager slots.)* **Turns stay.** Where only one run fits, a project's team and manager slots still take turns at being offered.
4. **The wait shown is the last poll's.** A project waits for memory while its last poll had a free slot and no room for its run: `cinderline status` and the page show it, and it is logged once when it starts, per project (no longer per slot). A poll with no free slot, or with room, ends it.

Rejected: an idle poll reserving fewer slots, or a fair order across projects (options 1 and 2 of the issue). Both keep the speculative hold and add bookkeeping to the budget, and an idle project's second offer could still shut out another project's second run poll after poll.

## Reason

On runner 0.9.3, three projects and a 20.5 GiB budget, CLR waited for memory with 16 GiB free: TE, idle, held a run's memory for its three free team slots and its manager slot while its poll was out, and CLR polled just behind it. `TestAnIdlePollShutsOutNoOtherProject` reproduced it: the project polling behind an idle one was not idle at any poll and never got its job. Reserving at the poll kept two loops from offering the same memory, but offering is free (a job is an offer, nothing is claimed before the first `next`), and reserving at start is enough to keep two runs off the same memory. The cost is a job offered to two projects where only one run fits: one starts, the other's is left and offered again.
