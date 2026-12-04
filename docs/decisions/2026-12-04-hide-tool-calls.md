# Decision 2026-12-04-hide-tool-calls

- **Status:** Accepted
- **Date:** 2026-12-04
- **Source:** Willem on CLR-361 ("Improve steps view": add a "Hide tool calls" option, on by default like Hide system messages, and improve the display of tool calls); built in CLR-361. Point 2 is the agent's, stated in its report for Willem's review. Adds to [2026-12-04-hide-system-messages](2026-12-04-hide-system-messages.md).

## Decision

1. **The timeline of an agent turn hides its tool calls, each with its result, until the switch "Hide tool calls" is turned off.** The switch is on by default, stands before "Hide system messages", and keeps its last choice in the browser as that one does. Like it, it is there only for a client with a parser, the filter and its count leave hidden calls out, and Raw lines still shows every line.
2. **A shown tool call names its tool and its input's first text field** (Bash's command, Read's file path) instead of the start of its JSON, and opens to each field of its input as written, without JSON's escapes. An input that is not a JSON object, such as one cut at its size limit, is shown as before.

## Reason

1. Willem: the tool calls, many per turn, say little to a person watching it; what the agent says is what matters.
2. Willem: "all those tool calls are not very insightful", and the tool's name was drawn one letter a line beside a long input.
