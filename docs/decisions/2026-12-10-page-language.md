# Decision 2026-12-10-page-language

- **Status:** Accepted
- **Date:** 2026-12-10
- **Source:** Willem, CLR-416, option D of four; the options were proposed by Claude. Follows point 3 of [2026-12-10-runner-texts-in-agent-language](2026-12-10-runner-texts-in-agent-language.md).

## Decision

1. **The local page comes in English, Dutch, German, Spanish and French**, the app's languages (CL-682). The translations are embedded files, with no npm and no build step ([2026-11-26-local-web-page](2026-11-26-local-web-page.md)).
2. **By default the page takes the app language of the first project in config order whose poll has answered with a language the page knows** (`PollResponse.locale`, CL-683). Until then, or for a value the page does not know, it is English.
3. **A language picker on the Settings page overrides that rule** for the whole page. Its default is the automatic choice of point 2.
4. **The CLI and the log stay English.**

Rejected:

- **B: the most recent poll answer wins.** The language could flip between page loads.
- **C: each project's pages in that project's owner's language.** One session would mix languages, for more code.
- **A without the picker.** Willem chose D, so that the user of the machine can choose the language themselves.

## Reason

On one machine the token owners are almost always the same person, so the first project's language is a stable and predictable default. The picker covers a runner whose projects belong to owners with different languages, and a user who wants the page in a language other than their app language. The CLI and the log are the runner's own texts for its operator and for debugging, and stay in one language.
