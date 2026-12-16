# Decision 2026-12-16-runner-git-no-lazy-fetch

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, CLR-456, from the audit CLR-455 finding 1.

## Decision

Every container the runner runs git in from a clone gets `GIT_NO_LAZY_FETCH=1`: `gitConfigEnv()` (the containers of `Stranded`, `refresh` and `fetchObjects`) and `gitAs`, the second line behind `cleanConfig`. This amends point 4 of 2026-12-16-runner-git-in-clones, whose premise that `Stranded`'s `symbolic-ref` and `branch -r --contains` "run no command from config" did not hold. `Stranded` stays as it is otherwise: one container over the whole runs volume read-write and the repo volume read-only, without `cleanConfig` (not in scope unless Willem says so: giving it per-clone mounts as `gitAs` has).

## Reason

A clone with a promisor (partial clone) remote makes git fetch a missing object lazily, and the lazy fetch runs `remote.<name>.uploadpack` through the shell. An agent can plant that config and remove an object its own HEAD's history needs, so `Stranded`'s `branch -r --contains HEAD` ran a command of the agent's choosing as uid 1000 with `/repo` readable and the whole runs volume writable — every other issue's clone. Reproduced with plain git 2.39.5; with `GIT_NO_LAZY_FETCH=1` git warns "lazy fetching disabled" and runs nothing. The env var is the one guard that also holds where `cleanConfig` does not run, and for the other runner git in a clone it is the second line the decision of 2026-12-16-runner-git-in-clones already keeps.
