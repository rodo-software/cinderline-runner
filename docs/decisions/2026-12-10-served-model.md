# Decision 2026-12-10-served-model

- **Status:** Accepted
- **Date:** 2026-12-10
- **Source:** Willem, CLR-417 (the runner's half of app CL-692), from the investigation on CL-691. The app's half is app decision 2026-12-10-served-model, of the same name: the contract field, storing it and showing it.

## Decision

1. **A usage entry sends `served_model`: the model the turn's own output names as the one that answered.** The runner reads it from the client's output only. It never asks the agent, never guesses, and never copies the model asked for into it. Where the output names none, the field is not sent. `model` stays the model Cinderline asked for. A value over the contract's 100 characters, or one that holds a secret the runner knows, is left out rather than clipped or redacted, because either would name another model.
2. **A turn served by several models reports the one with the most output tokens**, such as the main model beside a client's helper or subagent model.
3. **What each client offers, as read in the pinned versions:**
   - **Claude Code 2.1.316:** the `model` of the `assistant` events' messages, copied from the API's answer. A message counts once over its content blocks, and Claude Code's own `<synthetic>` messages are skipped. The output tokens per model are those the messages print, which come from the start of each message and may undercount; nothing better names the served model. The result's `modelUsage` and the init event's `model` name the model asked for, after the alias is resolved, so neither is read.
   - **Gemini CLI 0.67.0:** the keys of the result's `stats.models`, which Gemini CLI takes from the answer's `modelVersion`, else from the model it asked for. Helper models (router, compressor) are their own keys.
   - **Codex 0.167.0:** a normal turn names no model. When the server reroutes a turn, Codex prints an error item `model rerouted: <from> -> <to> (<reason>)`, and `<to>` is sent.
   - **OpenCode 1.19.5:** names none. Its JSON events carry no model, and it drops the `model` of the provider's chat-completion answer before it writes a step. For a runner's own provider, the provider check is the only way to know what the server serves.
   - **Mistral Vibe 3.2.1:** names none. It drops the answer's `model`, and its export names only the models asked for (`config.active_model`, `subagents[].model`).
   - **Antigravity CLI 1.5.26:** names none. Only `init.model` exists, the model asked for, and it is empty in the recorded runs.
4. **The transcript keeps it on the step's end line as `served_model`.** The run page shows "served by …" after the model asked for, but only where the two differ, so a runner's own provider asking for `<provider>/<id>` and being served `<id>` counts as equal. The debug MCP server's `get_run` gives it too.

## Reason

A usage entry's `model` was the slot's configured model echoed back. Nothing said which model answered. Eight runs on `cerebellum/qwen4` were signed by their agents as two different models, and nobody could say which was true. An agent's own word is no evidence, and a configured name says nothing about the server behind it. What a client read from the API's answer is a fact the runner can report. The most output tokens picks the model that did the turn's work over a helper that only routed or summarised.
