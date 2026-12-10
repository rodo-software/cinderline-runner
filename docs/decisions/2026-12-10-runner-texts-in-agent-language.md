# Decision 2026-12-10-runner-texts-in-agent-language

- **Status:** Accepted
- **Date:** 2026-12-10
- **Source:** Willem, CLR-410, option D of four, with two additions; the options were proposed by Claude.

## Decision

1. **The app shows the runner's texts on an issue in the language the agents write in** (the issue's person's agent language, CL-486), not in the reader's app language. The app builds them from the codes and values the runner already sends ([2026-12-01-runner-text-codes](2026-12-01-runner-text-codes.md)). That is app work, CL-681. Nothing changes in the runner.
2. **The app gets German, Spanish and French** next to English and Dutch (CL-682).
3. **The runner's local web page will come in those five languages**, in the token owner's app language as the poll answer sends it. That is a later issue, CLR-416, after the contract change CL-683.

Rejected:

- **A: the page's language taken from the browser.** Willem chose B (the app's language) for the page, as CLR-416.
- **C: the page in the agent language.** It offers 70 languages, and no one can check that many translations.

## Reason

In the issue's conversation view, the runner's messages read like agent messages, so they should be in the same language. The runner already sends a code and values for every text it composes, so the app can make each sentence in any language it has. The runner has nothing to add.
