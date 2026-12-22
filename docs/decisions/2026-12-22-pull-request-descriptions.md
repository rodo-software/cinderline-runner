# Decision 2026-12-22-pull-request-descriptions

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, CL-1107, and app decision 2026-12-22-pull-request-descriptions with its contract change CL-1108. Built in CLR-554.

## Decision

1. **The pull request's body comes from the app's `description`** when the `publish` step carries one: "Resolves REF in Cinderline.", a blank line and the description, redacted. Without it the body is the "Resolves" line and the ticket's text, as before.
2. **The runner only carries the text.** It never becomes a command, a path or an argument, and is not logged.
3. **The rest is unchanged:** the title, a `push_only` publish, which opens nothing, and the Review upkeep, whose pull requests have only the "Resolves" line.

A pull request that is already open keeps its body until CLR-555 sets the description on it too.

## Release

The app sends a description only to a runner of its `RunnerRules::DESCRIPTION_VERSION` or later, now a version no release reaches. CL-1110 sets it to the first release with both CLR-554 and CLR-555.

## Reason

The ticket's text is the prompt, not a description of the change. The agent that finished the work can describe it for the reviewer.
