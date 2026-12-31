# Decision 2026-12-31-highest-ticket-number

- **Status:** Accepted
- **Date:** 2026-12-31
- **Source:** Willem, answer C ("runner looks it up") on CL-1241; the app's record is 2026-12-31-restore-hold (contract change in CL-1249). This is the runner's part, CLR-619.

## Decision

1. **Only when asked.** After the app was restored from a backup, the poll's answer carries `highest_ticket_number`: an `id` and the project's `keys`, the current one and its earlier ones. Without it the runner fetches and sends nothing extra. A project without a repository is never searched.
2. **What the runner reads.** It fetches the repository into its own copy, as before a run, and reads two things there: the names of the forge's branches, and the titles of all commits on the base branch. No agent, clone or run starts, and no ticket text is read.
3. **What counts.** `cinderline/<KEY>-<n>` as a branch and `<KEY>-<n>` at the start of a title, for each key, in capitals as the app sends it. `<KEY>-<n>.<m>` counts as `<n>`. A number directly followed by a letter, a digit, `-` or `_` is not a ticket number, nor are digits that do not fit in an int64.
4. **What it reports.** The next poll carries the `id` and the highest `number`, or `null` when there is none, once. An empty repository has none. The app decides what to do with it.
5. **Beside the loop.** The search holds up no poll and no run, and one runs at a time. A drain or a stop waits for it. It does not start while Docker is not fine.
6. **A failed search** is a warning in the log and reports nothing. The app asks in every answer, and the runner searches again no sooner than five minutes after the last search ended.

## Reason

A new ticket with the number of a lost one would continue on that ticket's branch. The repository knows which numbers have work, and only the runner can read it. Willem chose this over only a jump in the numbers and over filling them in by hand.

## Assumptions (open to Willem's veto)

- **Five minutes between searches, also after one that succeeded:** the app goes on asking when it finds the number too high to believe, and a fetch at every poll would load the forge for nothing.
- **A repository with branches but without the project's base branch is a failed search,** not "none": its titles are not known.
- **A number the app's `422` refused with its poll is dropped,** as review facts are (CLR-577), so it cannot keep the project from its polls.
- **A rescue branch (`cinderline/rescue/<KEY>-<n>-<commit>`) does not count:** the ticket's own branch was on the forge when it was made.
