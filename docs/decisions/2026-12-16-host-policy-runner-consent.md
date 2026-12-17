# Decision 2026-12-16-host-policy-runner-consent

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, answer A on the audit CLR-455's finding 11, as proposed; built in CLR-471.

## Decision

1. **A runner-wide `consent` is stored as `host_policy: "consent"`** and counts as its level when the levels merge: a project's or provider's `log` does not loosen it. `manage.SetHostPolicy` no longer writes a runner-wide consent as nothing.
2. **`cinderline host-policy clear` without `--project` or `--provider` keeps writing nothing**: a runner that made no choice still lets a project choose `log`. Existing configs do not change: an empty runner policy stays "not set".
3. **The page and `cinderline host-policy` show the difference** between a `consent` that is set and the one that is only the default, as they do for a project's and a provider's level.

## Reason

Audit CLR-455 finding 11: `manage.SetHostPolicy` wrote a runner-wide consent as no field, so it was the same as no choice at all. `cinderline host-policy consent` followed by `cinderline host-policy log --project X` gave project X's runs `OpenHosts=true`: a runner-wide consent was silently loosened by a project's log, against the rule "a stricter level is never loosened by a looser one on another", and the unit test of `{runner consent, project log}` giving `consent (runner)` named an input the CLI and the page could not make. Willem chose option A of the finding's proposal: store the consent, keep `clear` writing nothing, and show set consent apart from the default.
