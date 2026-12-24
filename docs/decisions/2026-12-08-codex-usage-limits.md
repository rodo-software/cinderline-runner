# Decision 2026-12-08-codex-usage-limits

- **Status:** Accepted; built in CLR-363
- **Date:** 2026-12-08
- **Source:** Willem on CLR-363, after its research: "I want to implement option A, simply get the usage stats from the API." The setting shape is CLR-362's (decision 2026-12-05-claude-usage-limits), as the issue asked.
- **Extended by:** [2026-12-24-codex-limit-hold](2026-12-24-codex-limit-hold.md): the windows are also read after a failed turn, and a full one holds the sign-in without a percentage.

## Decision

1. **Where the numbers come from (option A).** For a Codex ChatGPT sign-in, the runner asks Codex's own `app-server` for `account/rateLimits/read`. It asks in the container that lists Codex's models (decision 2026-11-24-model-lists), every 10 minutes per project, with no params. That is no turn, no model usage and no extra container. Codex makes the call to `chatgpt.com/backend-api/wham/usage` itself, so the ChatGPT token never leaves Codex's container. The request is part of app-server's documented v2 API (not experimental). Its window fields were the same in 0.100.0, 0.120.0, 0.140.0, 0.160.0, 0.167.0 (the pin) and 0.174.0. Codex's own `/status` uses the same request. `codex exec --json`, which runs a turn, prints no rate limits.
2. **What is read.** `result.rateLimits`, the `codex` bucket: `primary` and `secondary`, each `{usedPercent, windowDurationMins, resetsAt}`. A window is told by its length within 5%, as Codex's `/status` tells it, not by being primary or secondary: about 300 minutes is the 5-hour window, about 10080 the weekly one. `rateLimitsByLimitId` (other metered buckets) and `credits` are not read.
3. **Fail safe.** An error answer, an answer without `rateLimits`, or one whose windows have another length, no length or no reset, holds nothing back. It shows as "unknown" and is logged once at Warn. No answer at all changes nothing. A window whose reset has passed counts as 0. A missing or failed answer never fails the model list.
4. **Per sign-in, as for Claude.** The runner keeps the last seen per sign-in (the runner's, or a project's own) in `codex-windows.json` next to `claude-windows.json`. `login codex` and `key set|delete codex` forget that sign-in's entry (CLR-384). An API key is never asked and never held. That is decided from the runner's own credential choice, not from Codex's answer.
5. **The limits.** Two runner-wide percents, `codex_five_hour_limit` and `codex_week_limit` in config.json, 1 to 100 each, unset meaning no limit. They are set with `cinderline codex-limits` and in Settings → Runs, which also shows what was last seen. The hold is CLR-362's: the report sends a ready `codex` as `usage_held` with the window in `held`, so the app offers no issue with a Codex agent and runs the rest. Runs already going carry on. The contract and the app need no change.

## Reason

Willem wants the same room on his ChatGPT subscription as on his Claude one. Of the options of CLR-363, this one reads Codex's own documented API without a turn, includes his own Codex use, and keeps the token inside the CLI. The other options were rejected:
- reading the session file after each turn (internal, and only as fresh as the last turn);
- running turns through `app-server` (a rewrite);
- calling ChatGPT's endpoint with the token (outside the CLI).

What it costs: the numbers can be up to 10 minutes old, so a run can still start just over a limit.
