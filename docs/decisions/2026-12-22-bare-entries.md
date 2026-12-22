# Decision 2026-12-22-bare-entries

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, CL-835, his answer to question 1, and app decision 2026-12-22-bare-entries with its contract change CL-1088. Built in CLR-551. Amends "a turn without a scoped token runs without the project's files" of 2026-11-06-m3-parity-gaps.

## Decision

1. **A bare entry reads the repository's own instruction files.** When a `run` step carries `repository_instructions` true, the turn loads the repository's instruction files (`AGENTS.md`, `CLAUDE.md`) and project configuration exactly as a turn with a token does, although it has no token. It gets no Cinderline MCP server and no `CINDERLINE_TOKEN`.
2. **Every other turn is as before.** Without the field, or with it false, a turn without a token does not load them. A turn with a token loads them whatever the field says.
3. **Nothing else hangs on the field.** The prompt goes to the client unchanged, and the job's own lists say which skill packages, library skills and connections are mounted; for a bare entry they are empty.

Per client, what the field switches: Claude Code leaves out `CLAUDE_CODE_DISABLE_CLAUDE_MDS=1`, Codex `project_doc_max_bytes=0` and OpenCode `OPENCODE_DISABLE_PROJECT_CONFIG=1`; Mistral Vibe gets `--trust`; Gemini CLI gets `AGENTS.md` as a context file next to `GEMINI.md`. Antigravity CLI always loads its files, so nothing changes there.

## Release

The app offers a bare entry only to a runner of its setting `CINDERLINE_BARE_ENTRY_RUNNER_VERSION` or later, and to none while that is empty. The first release whose notes list CLR-551 is the first that speaks the field: after that release, Willem sets the setting to its version.

## Reason

A bare entry shows what a model does without Cinderline. The instruction files belong to the repository, not to Cinderline, and the bare client would read them in a plain checkout; hidden, a difference between a normal and a bare entry could come from either.
