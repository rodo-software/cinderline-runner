# Decision 2026-11-28-output-colours

- **Status:** Accepted
- **Date:** 2026-11-28
- **Source:** Willem on CLR-323: a check's output showed its colour codes as text (`[32m✓[39m`) on the run page; it should look as a good CLI shows it, coloured, and be scrollable and searchable after the run. The filter below and the palette are the agent's, stated in its report for Willem's review.

## Decision

1. **A step's output keeps its colours.** The daemon cleans each out line, and the text of each tool result, with the cleaning of decision 2026-11-18-verbose-agent-output (`internal/ansi`): only text, tabs and colour codes survive, and a carriage return keeps a progress bar's last frame. The page draws the colour codes in 16 colours of its own, in light and dark, plus the 256 and RGB colours. This amends "colour only for status and actions" of decision 2026-11-27-web-look for output only: those are the output's own colours. The stored line stays raw; Raw lines shows the cleaned text.
2. **Text that holds a secret once its colour codes are gone is redacted and shown without colours**, as removing escapes may join a secret they split.
3. **Each step's output has a filter**, like the Log page's: only the lines, or the timeline's entries, that hold its text, case aside, with their count. It works on what the page holds, the newest 20,000 lines of a step; searching across transcripts stays out of scope (decision 2026-11-26-local-web-page).

## Reason

1. The transcript keeps the container's output raw, and the browser hides only the escape character, so every code showed as text. The cleaning already existed and was tested for `run -v`.
2. A browser shows the text between colour codes joined, as a terminal does.
3. The Log page has a filter of the same kind; the browser's own find still searches in place.
