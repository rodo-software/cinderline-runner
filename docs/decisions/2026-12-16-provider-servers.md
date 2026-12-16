# Decision 2026-12-16-provider-servers

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, CL-800 (planned 2026-12-15 and 2026-12-16, questions 1 to 6 and his comment there), the feature "Provider servers: one model on several servers"; built from CLR-439 on. What Willem did not decide is marked **Assumption**.
- **Amends:** the "Model providers" rules of [current.md](current.md) (a provider's one base URL and key, `max_agents` and lookahead per provider, the model fetch per provider) and [2026-11-28-provider-cards](2026-11-28-provider-cards.md).

## Decision

A provider on the runner becomes a name with one or more **servers**. The runner picks a server for each run and keeps it. The app and the contract do not change: `model_providers`, `provider_models`, `free_providers`, `provider_places`, `waiting` and `job.provider` still name a provider, never a server, and the app never learns URLs or keys.

1. **The runner picks** (question 1, A). Only the runner sees every project, workspace and Cinderline instance that shares a server, so the pick sits where the places are counted (app decision 2026-11-25-provider-places: the runner counts, the app orders).
2. **A limit per server** (Willem: "every provider needs its own max_agents"; question 2, C). Each server has its own base URL, optional key, `max_agents` and lookahead. A limit per model on a server is a later feature: it needs places per model in the contract.
3. **One provider, one model list** (question 3, A). A provider offers the models that every one of its servers lists under the same id. There is no alias: where servers name a model differently, the name is set on the server (llama-server `--alias`, vLLM `--served-model-name`).
4. **The pick** (question 4, C). A run that needs the provider and has no server yet takes, among the servers with a free place, the one with the fewest runs in play; on a tie, the first in config order. `provider_places` gives a provider's free places as the sum over its servers, and the app offers an issue when the sum is above 0, as today.
5. **A run keeps its server until it ends.** Every turn of the run on that provider goes to that server, also while it waits for a turn there. Nothing moves a run mid-run.
6. **A ticket returns to its own server** (Willem's comment on CL-800; question 5, A). A next run of the same ticket goes to the server of its last run while the runner holds a session of the ticket. When that server is full and another has a free place, the run moves there by point 4, and that server becomes the ticket's own.
7. **A dead server is left out** (question 6, C). A server whose last model fetch failed gets no new run, its places are not counted and its list is not needed for the provider's models, until a fetch answers again. The runner also asks a server right before it gives it a run.

### Config and keys

- **Assumption:** a server has no name; it is known by its base URL, unique within its provider. The rules of a provider today hold per server: `max_agents` and lookahead 0 to 100, a lookahead needs `max_agents`, and no server on the page's port on the runner's own machine.
- **Assumption:** a config written before this feature loads, with no step for the user, as a provider with one server and behaves exactly as today. A provider's own `base_url`, `max_agents` and `lookahead` are its first server, and `more_servers` lists the others (`[{"base_url": ..., "max_agents": ..., "lookahead": ...}]`). So a provider of one server reads and writes exactly as before, also for an older runner (CLR-439).
- **Assumption:** `free` stays per provider, because the app prices a model per provider; lookahead is per server, as it is defined against `max_agents`.
- **Assumption:** each server has its own optional key. The first server's key is the provider's key of today (`provider:NAME`), so an existing key stays without being entered again; another server's is `provider:NAME@URL`. Removing a server removes its key; removing the first makes the next one the first, and its key becomes the provider's.
- **Assumption:** a provider with a server without `max_agents` has no limit and is not listed in `provider_places`, as a provider without `max_agents` today.

### Places and the pick

- Turns in flight and runs in play are counted per server. A server's free places are `max_agents + lookahead` less its runs in play. A provider's `free` is the sum over its servers, less what other projects' polls hold; a place is still in one outstanding poll at a time.
- A run gets its server when it first needs the provider: at the job's start when the job names the provider, else at its first turn on it. It is in play on the provider from that moment.
- **Assumption:** a run that reaches the provider when no server has a free place (a later turn of a mixed team, which the runner never refuses) takes the server with the fewest runs in play of all, ties to the first, and waits there for its turn, as today.
- A turn's model stays `<provider>/<model id>`. OpenCode gets the run's server's base URL and key for that turn only, and the egress proxy opens exactly that server's host and port for that turn. Because the model string does not change, a session resumes on another server without a new session, and the app's usage, prices and served-model reading are untouched.
- One `slog` line when a run gets a server, with the provider, the server and why (the job names the provider, its first turn on it; later: its own, moved), and one when a server is left out or comes back.

### Models and a dead server (later tickets of the feature)

- Each server is asked `GET <base URL>/models` with its key, at start and every 10 minutes, 5 seconds each, as a provider is today. The provider's list is the ids every server not left out lists. **Assumption:** its `models_age` is the age of the oldest of those lists. Until that ticket, a provider reports its first server's list, fetched as today.
- Before a run gets a server, the runner asks that server once. **Assumption:** the same `GET /models` request with the same 5 seconds; a server that fails is left out as after a failed fetch, and the next by the rule is asked.
- **Assumption:** when every server of a provider is left out, the provider behaves as one dead provider does today: its last good list with its growing age, its places as counted, and a run takes the server the rule gives; its turn fails as today. The runner never refuses a run.
- **Assumption:** a provider with one server is not asked before a run, as there is nothing to choose.
- A run already on a server that goes down keeps it; its turn fails as today.

### A ticket's own server (a later ticket)

- The ticket's session note records, per provider, the server of its last run: a cache the runner may lose, like the note (decision 0091: no run table).
- **Assumption:** the own server is forgotten when the note names no session any more or the server is no longer in the config.

### CLI and page

- `add-provider NAME URL` keeps adding a provider with its first server. **Assumption** (the names are the ticket's): `add-server [--max-agents N] [--lookahead N] NAME URL` adds a server and asks for its key, `set-server NAME URL --max-agents N --lookahead N` changes one, `remove-server NAME URL` removes one (the last goes only with `remove-provider`), `key set|delete provider:NAME@URL` sets or deletes a server's key, and `list-providers` prints a line per server. `set-provider --max-agents/--lookahead` sets the first server's. Each change reloads a running runner. `check-provider` checks every server (a later ticket).
- The runner's page shows each provider's servers on its card, each with its URL, most agents at once, lookahead and key, and lets a person add and remove one (a later ticket; amends 2026-11-28-provider-cards).
- **Assumption:** the app shows nothing about servers; which server ran a turn is in the runner's log.

### Out of scope

A limit per model on a server, an alias per server, weighting, per-request load balancing, moving a run mid-run, several runners sharing one server (each counts its own runs), starting or watching model servers (decision 2026-11-11-no-local-model-work), and any change to the app or the contract.

## Reason

Willem runs one local model on a server that takes one job at a time and adds a second server for the same model. With a provider of one URL the second server had to be a second provider, so each team was tied to one server, which queued work while the other sat idle; agent fallbacks do not help, as a busy local server queues requests instead of failing. A run that keeps its server uses that server's prompt cache, and the fewest runs in play spreads runs without a weight to tune.
