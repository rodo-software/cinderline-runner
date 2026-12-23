# Decision 2026-12-23-heading-is-no-conflict-marker

- **Status:** Accepted
- **Date:** 2026-12-23
- **Source:** Willem on CLR-570 (audit CLR-556, finding 9), answer A. Built in CLR-570.

## Decision

A file of a diverged branch's head has a conflict marker when one of its lines starts with `<<<<<<<` or `>>>>>>>`. A line of only `=======` no longer counts.

## Reason

`=======` also underlines a 7-letter heading, such as `License`. The search covers the whole tree of the head, so one such file, even one the branch never touched, made the runner refuse every push for `keep_runner` and `combine`; only `keep_forge` worked.

Every conflict git writes also has the other two lines. Accepted: a conflict where someone removed those two and left the `=======` is no longer seen.

## Open in the app's repository

The description of `conflict_markers` in `docs/runner-api/openapi.yaml` still names the old search, with `^=======$`. The contract is changed there first and then copied here.
