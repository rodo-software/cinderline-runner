# Decision 2026-12-04-hide-system-messages

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-358 ("Show less step info by default in Run view": hide the boxes with the dashed border by default, call the option "Hide system messages", on by default); built in CLR-358. Point 2 is the agent's, stated in its report for Willem's review. Amends "any line a parser does not know is shown as the raw line" of [2026-11-26-local-web-page](2026-11-26-local-web-page.md).

## Decision

1. **The timeline of an agent turn hides its system messages until the switch "Hide system messages" is turned off.** A system message is a timeline entry that is the raw line: a line the client's parser does not know, in the box with the dashed border. The switch is on by default, stands above the timeline beside Raw lines, and its last choice is kept in the browser, as Raw lines' is. The filter and its count leave hidden system messages out. Raw lines still shows every line.
2. **Only turns of a client with a parser (Claude Code and Codex) have the switch.** Every line of another client's turn (OpenCode, Gemini) is a raw line, so its timeline shows them all, as before.

## Reason

1. A turn's timeline was mostly lines that say nothing to a person watching it (the client's start line, its rate-limit and status lines), between what the agent says and its tools' output.
2. Hiding the raw lines of a client without a parser would leave its timeline empty by default: those lines are the agent's own output, not system messages.
