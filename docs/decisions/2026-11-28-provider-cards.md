# Decision 2026-11-28-provider-cards

- **Status:** Accepted
- **Date:** 2026-11-28
- **Source:** Willem on CLR-322: the Providers page as a list of cards, one per provider, over several lines, instead of a table whose API key column took too much width; and the Add form behind a modal, not on the page. The layout of a card below is the agent's, stated in its report for Willem's review.

## Decision

1. **Each provider is a card.** This amends "only something that needs you is drawn in a box" of decision 2026-11-27-web-look for this page only. A card has a thin rule round it, no status colour, so the box of what needs you still stands out. Its lines: the name with Remove; the base URL; Free, most agents at once, lookahead and Save; the API key, whether it is set, and Set and Delete.
2. **Add provider is a button at the head of the page** that opens the Add form in a modal dialog. Cancel, Escape and a provider added close it and empty it, so a typed key stays nowhere on the page.

## Reason

1. The table had eight columns; the key's form made it wider than the page, so it scrolled sideways. On lines of their own every field has its label in view.
2. Providers are added rarely; the form took more room than the list it adds to.
