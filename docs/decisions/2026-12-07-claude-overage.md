# Decision 2026-12-07-claude-overage

- **Status:** Accepted
- **Date:** 2026-12-07
- **Source:** CLR-385 (a Claude turn served on overage was reported as "usage limit reached", and the app blocked its issue).

## Decision

1. **Not a usage limit.** A Claude turn whose latest `rate_limit_event` has `status: "rejected"` and `isUsingOverage: true` did not hit the usage limit: the turn is served on overage. With `isUsingOverage: false`, or without the field, `rejected` is a hit, as before. The result's own `api_error: "usage_limit_reached"` is always a hit.
2. **Where it was read.** In the bundle of Claude Code 2.1.316, the runner's pin, the `linux-x64` binary whose SHA-256 is the one in `internal/tools/pins.go` (from downloads.claude.ai, and the same file from the npm package `@anthropic-ai/claude-code-linux-x64`). Also in 2.1.332, and in 2.1.337 as the issue quotes it. All three set `isUsingOverage` to `status === "rejected" && (overageStatus === "allowed" || overageStatus === "allowed_warning")` from the `anthropic-ratelimit-unified-*` headers, and copy it into the event's `rate_limit_info`. 2.1.316's mock limiter refuses a request only when the status is `rejected` and the overage status is missing or `rejected`.
3. **The hold.** The windows of such an event are still kept (decision 2026-12-05-claude-usage-limits). While a sign-in runs on overage, its used-up window reads 100%, so any `claude-limits` limit that is set holds new Claude runs on that sign-in until the window resets. With no limit set, the default, new runs go on, on overage. Runs already going carry on either way.
4. **Open.** Whether a person can choose to stop runs at the included limit instead of going on, on overage, is Willem's decision and not part of this record.

## Reason

A turn served on overage did its work and used the account. Reporting it as a usage limit got the issue blocked; a person moved it back and the next turn did the same. The hold already keeps a limited sign-in from starting new runs on overage, so no new setting is needed for that.
