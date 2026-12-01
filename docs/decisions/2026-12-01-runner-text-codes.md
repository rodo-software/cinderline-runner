# Decision 2026-12-01-runner-text-codes

- **Status:** Accepted
- **Date:** 2026-12-01
- **Source:** Willem on CL-506 (app feature "App texts as data: translatable, and no logic on text", answer 3: B: the runner sends a code and values for each sentence of its own), app decision 2026-11-30-app-texts-as-data; the contract change is CL-521, built here in CLR-344 (a step's report) and CLR-345 (workspace notes and report errors).

## Decision

1. **Beside each text of a step's report the runner composes itself, it sends a code and the code's values**, as the contract's `TextCode` and `TextValues` name them: `last.error_code`/`error_values`, `last.reason_code`/`reason_values`, `review[].reason_code`/`reason_values`, and a failed check's `description_code`/`description_values` and `log_code`/`log_values`. Beside each workspace note it sends one `workspace.note_codes` entry, in the order of the notes, and beside each report error `message_code`/`message_values`.
2. **The text stays as it is.** It is the fallback for an app that does not know the code, and the runner's own log. An app that ignores the new fields gets the same report as before: a text without a code sends no new field.
3. **A tool's own output is a value, never a code:** git's and docker's words, the forge's words, a CI log. Values are redacted and lose their URLs as the text does; when their strings together are over the text's cap, neither code nor values go, and the app shows the text.
4. **No runner logic reads a code or a text.** A code is set where its sentence is made (`internal/text`: an error carries its code, `text.Of` reads it only from the error itself, so a text that wraps another says more than the inner code and goes without one).

## Reason

The app shows its texts in each reader's language. It cannot translate a sentence the runner wrote, but it can make one from a code and its values.

## Not coded

The texts listed in the CLR-344 report as having no code in the contract go without one. Every workspace note and report error has its code (CLR-345).
