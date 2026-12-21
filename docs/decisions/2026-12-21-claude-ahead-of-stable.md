# Decision 2026-12-21-claude-ahead-of-stable

- **Status:** Accepted
- **Date:** 2026-12-21
- **Source:** Willem on CL-956, answer 1, option B, for the feature *New models: there fast, and replaced in one go*. Built in CLR-489. It amends point 1 of 2026-11-27-agent-cli-updates for Claude Code.

## Decision

1. **Claude Code follows `stable`, and goes ahead to `latest` for a new model.** At each update the runner also resolves Claude Code's `latest` channel of `downloads.claude.ai/claude-code-releases/` and its `manifest.json`, validated as `stable` is. When `latest` is newer than both the live Claude Code and `stable`, its tools volume is filled and each running project whose live Claude Code is ready and listed models lists the new one's models with its own credential, as `client.Models` builds them. A model it lists that the project's live list lacks, in any project, is a new model. Then `latest` is the candidate: it passes the same check as every update and goes live for the runs that start after it.
2. **The mark.** `tools/versions.json` records `claude_ahead`: the version taken and the new models. A state file without it follows `stable`.
3. **The hold.** While the mark is there and `stable` is older than its version, `stable` is not taken. A newer `latest` is taken only for a model the live list lacks.
4. **The return.** Once `stable` reaches or passes the marked version, the mark goes and the runner follows `stable` again. Versions are compared by their numbers, part by part.
5. **A pin wins.** A pinned Claude Code asks no `latest`, and the update after a pin removes the mark.
6. **A failure changes nothing.** A `latest` that cannot be resolved, filled, listed or checked is a warning in the log, tried again at the next update, and does not hold back `stable` or the other CLIs. A `latest` that lists no new model is asked once per daemon start; its volume goes as any other unused one.
7. **Log** one line at the jump, with the version and the models, and one at the return.
8. **`cinderline pin`** shows a marked Claude Code as `claude 2.1.360, ahead of stable for claude-opus-5-6`, an unmarked one as following its stable channel and going ahead to latest for a new model, and a pinned one as pinned; its help says the same (CLR-490).

## Reason

`stable` runs about a week behind `latest`, so every new Anthropic model waited about a week on every runner; Opus 5.6 showed it. Willem kept `stable` for its settled releases and goes ahead only for the case that hurt: a model the live one cannot list. Every new `latest` is downloaded once per platform set in use to ask it, also when it brings no model.
