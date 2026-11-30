# Decision 2026-11-30-runner-wide-credentials

- **Status:** Accepted
- **Date:** 2026-11-30
- **Source:** Willem on CLR-327, question 2, answer B (feature "First-run setup on macOS"). The order of the four places is an assumption of the feature's spec, which extends "a stored key wins over a login" (decision 2026-11-19-login-replaces-key). Keys built in CLR-329, on the page in CLR-331; the sign-in tickets add to this record.

## Decision

1. Model keys and sign-ins can be stored once for the runner, for every project without its own. This replaces "model keys are per project" (decision 2026-11-10-model-keys) as the default; a project's own key or sign-in still wins.
2. A turn's credential for a client is the first that exists of: the project's key, the project's sign-in, the runner's key, the runner's sign-in. The order lives in one place, `modelCredential` in `internal/run/project.go`. OpenCode has no sign-in: its OpenRouter key is the project's, else the runner's.
3. Everything that asks which credential a project's client has follows that order: client detection, the model lists, `model_providers` (`openrouter` when the project has an OpenRouter key by the order), the hosts a turn may reach and the credential that enters the container. Only the one credential the turn needs enters it.
4. The runner's keys are held under the owner of the providers' keys (`secrets.Runner`), in the keychain like every secret, redacted like every secret, and removed by `uninstall`. `key set CLIENT`, `key delete CLIENT` and `key list` without `--project` manage them, through `internal/manage`; each change reloads a running runner; no key is printed back.
5. `add` keeps asking for a project's own keys; for a client the runner has a key for, its prompt says an empty answer uses the runner's key.
6. The runner API contract does not change: the poll's report keeps its shape.
7. The web page manages the runner's keys as the CLI does (CLR-331): `GET /api/keys` says which of the four are set, `PUT` and `DELETE /api/keys/CLIENT` set and delete one, through `internal/manage`, each reloading a running runner; no answer or error holds a value, and `/api/keys` takes only a client, not a provider. Settings has a section **Model keys**, after Runner and before Web page: keys are set once and replaced rarely, more often than the port. Per client (Claude Code, OpenCode, Codex, Gemini CLI) it shows whether the key is set, a field to set or replace it and Delete, under one line saying that every project without a key or sign-in of its own uses these and bills those accounts. A project's page says, where a client's key is not set, that the runner's key is used when there is one, linking to the section.

## Reason

Every model key belonged to one project, so a new user could not give the runner a key before a project existed, and every further project asked again. Every project without its own key now bills the same account.
