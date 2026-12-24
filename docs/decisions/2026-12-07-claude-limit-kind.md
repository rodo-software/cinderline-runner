# Decision 2026-12-07-claude-limit-kind

- **Status:** Accepted; the app's side built in CL-618
- **Date:** 2026-12-07
- **Source:** CLR-387, the runner's side of CL-618 (the `usage_limit` outcome names the kind of limit). The list of kinds is the app's; this record is the runner's mapping to it, which Anthropic does not document.
- **Changed by:** [2026-12-24-codex-limit-hold](2026-12-24-codex-limit-hold.md): Codex sends `session` or `week`, from its windows.

## Decision

1. **What is sent.** A `run` step with outcome `usage_limit` on a Claude turn sends `limit`, mapped from the latest `rate_limit_event` when that event itself refused the turn: `status: "rejected"`, not on overage (decision 2026-12-07-claude-overage). A hit known only from the result's `api_error: "usage_limit_reached"`, after an event that was `allowed` or on overage, sends no `limit`, as that event's limit did not refuse the turn. The mapping is in this table. Anything else, a turn without such an event, Codex, Gemini CLI and OpenCode send no `limit`, so the app names no limit.

   | `rateLimitType` | `overageDisabledReason` | `limit` |
   |---|---|---|
   | `five_hour` | any | `session` |
   | `seven_day` | any | `week` |
   | `seven_day_opus`, `seven_day_sonnet`, `seven_day_overage_included` | any | `model_week` |
   | `overage` | any | `credits` |
   | absent | `overage_not_provisioned`, `org_level_disabled`, `org_level_disabled_until`, `out_of_credits`, `seat_tier_level_disabled`, `member_level_disabled`, `seat_tier_zero_credit_limit`, `group_zero_credit_limit`, `member_zero_credit_limit`, `org_service_level_disabled` | `credits` |
   | absent | absent, `fetch_error`, `unknown`, `no_limits_configured`, or another value | none |
   | any other value | any | none |

2. **Where it was read.** It was read in the bundle of Claude Code 2.1.316, the runner's pin: the npm package `@anthropic-ai/claude-code-linux-arm64@2.1.316`, whose binary has the SHA-256 that `internal/tools/pins.go` gives for `linux-arm64`. Its event schema lists the six `rateLimitType` values and the thirteen `overageDisabledReason` values above. In that version:
   - Claude Code's own labels are `five_hour` "5-hour limit", `seven_day` "weekly limit", `seven_day_opus` "Opus limit", `seven_day_sonnet` "Sonnet limit", `seven_day_overage_included` "Fable limit" and `overage` "usage credit limit".
   - It groups `seven_day_opus`, `seven_day_sonnet` and `seven_day_overage_included` as "model".
   - It describes `seven_day_overage_included` as the "overage-included weekly (per-model bucket)" window.
   - A refusal for a model that needs usage credits (its `model_requires_usage_credits`) carries `rateLimitType` only when the response named a claim, and otherwise the disabled reason. The event rewrites `org_spend_cap_reached` to `org_level_disabled_until`.
3. **`seven_day_overage_included` is `model_week`, not `credits`.** It is a weekly allowance of one model that comes back at its reset. The `credits` comment says that waiting for the reset will not help, and leaves the reset out, which would be wrong here.
4. **A window wins over a reason.** A `rateLimitType` of a window gives that window's kind whatever `overageDisabledReason` says: the reason only says why the turn did not go on, on credits.
5. **A new Claude Code version** that adds a value sends no `limit` for it until this table is updated after reading that version's bundle.

## Reason

A person whose run stopped at a usage limit got the same comment whatever the limit was, and in the case behind CL-618 looked at the wrong thing. Only the runner sees Claude Code's event. The values are undocumented, so the runner maps only those it has read, and sends nothing rather than a guess.
