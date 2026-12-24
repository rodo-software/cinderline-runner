# Decision 2026-12-05-claude-usage-limits

- **Status:** Accepted; the app's side built in CL-604
- **Date:** 2026-12-05
- **Source:** Willem on CLR-362 (the limits, the settings, the cache), and on its question of 2026-12-05 (option C: the app skips the issues, not the runner).
- **Extended by:** [2026-12-24-limit-hold](2026-12-24-limit-hold.md): a turn that hits the subscription's own limit holds the sign-in too, without a percentage.

## Decision

1. **What is kept.** For each Claude subscription, the runner keeps the last `utilization` and `resetsAt` of the `five_hour` and `seven_day` windows that a turn reported in its `rate_limit_event` (`unifiedWindows`, which Anthropic does not document), with the time it was seen. There is one per sign-in: the runner's sign-in or `setup-token` token, and each project's own. It is a cache on disk next to the session notes (`claude-windows.json`). A window whose reset has passed counts as 0. An API key has no windows and is never held back. An event without `unifiedWindows` holds nothing back, is logged once at Warn, and shows as "unknown".
2. **The limits.** Two runner-wide percents, `claude_five_hour_limit` and `claude_week_limit` in config.json, 1 to 100 each; unset means no limit, which is the default. They are set through `manage.SetClaudeLimits`, from the `claude-limits` command and from Settings → Runs, which also shows what was last seen. A running runner takes them at once, without waiting for its loops to drain.
3. **What is held back.** Only new runs with a Claude agent on a sign-in at or over a limit wait. Issues whose team has no Claude agent keep running, and runs already going, with their next steps, carry on. Workers count: they use the same window.
4. **How (Willem: option C).** The runner reports the project's `claude` client in a new state, `usage_held`, with the window that holds it back. The app passes over the issues with a Claude agent, offers the next ones, and writes the progress line. This is a contract change, made in the app repository first and then copied here. The two rejected options were: the runner declining a Claude job (A), which would hold back the non-Claude issues behind it in board order; and the runner holding the project's slots (B).
5. Numbers come only from the runner's own turns. A person's own Claude use in between is seen at the next turn. There is no probe turn.

## Reason

Willem wants room left on a subscription for his own Claude use, and no run stopped halfway at 100%. He wants issues that do not use Claude to go on regardless (option C), and the app is the only side that knows an issue's agents before it offers the issue.
