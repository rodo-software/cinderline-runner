# Decision 2026-12-10-check-provider

- **Status:** Accepted
- **Date:** 2026-12-10
- **Source:** Willem, CLR-418 (answer A), from the investigation on CL-691.

## Decision

1. **`cinderline check-provider NAME MODEL` is the only provider check.** It sends one chat completion of a few tokens, without tools, from the runner's own machine with the provider's key. It prints whether the provider's `/models` lists MODEL, the `model` the answer names, its `system_fingerprint` and `provider` when present, and the time it took. It exits 1 when the answer names another id (an exact comparison), and also on an unreachable provider, a refused key or an unknown model, each in one line. Its output goes through redact.
2. **Nothing checks by itself:** neither `add-provider` nor a turn's first use of a `NAME/MODEL` runs the check or logs a difference.

## Reason

A model id on a runner's own provider is only a name the server maps as it likes, and before this the runner had no way to rule the provider out. The command answers that on demand. A check on add has no model to ask for. A check on a turn's first use would put a paid request, which can wait up to two minutes, on the daemon's turn path, and it would need a "checked once" cache. Either can be added once the command has found a real case.
