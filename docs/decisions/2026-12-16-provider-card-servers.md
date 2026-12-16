# Decision 2026-12-16-provider-card-servers

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, CL-800 (the feature "Provider servers: one model on several servers"; the point on the page of [2026-12-16-provider-servers](2026-12-16-provider-servers.md)); built from CLR-441. What Willem did not decide is marked **Assumption**.
- **Amends:** the lines of a provider card of [2026-11-28-provider-cards](2026-11-28-provider-cards.md).

## Decision

The Providers page's card shows and changes a provider's servers, so a runner owner needs no config edit for them:

1. **The card keeps** the provider's name with Remove and its Free mark. Its one base URL and its one limits line go: each server has its own.
2. **One block per server**: its base URL, most agents at once, lookahead and Save; its key, whether it is set, with Set and Delete; and Remove for the server. The last server has no Remove: the provider's Remove takes it. Any server has Remove while the provider has another, as `remove-server` allows. An "Add server" line takes a base URL and the optional limits; **Assumption:** a server's key is set on its block after it is added, as the line takes no key.
3. **A server is shown by its base URL**, as it has no name (**Assumption**, from 2026-12-16-provider-servers).
4. **Every change goes through `internal/manage`**, the path the CLI uses (`AddServer`, `SetServer`, `RemoveServer`, `key set|delete provider:NAME@URL`): the page adds no rule of its own, and a change reloads the running runner, as today. A key is never sent to the page: only whether it is set.
5. The card keeps the look of 2026-11-27-web-look and 2026-11-28-provider-cards: a thin rule between the blocks, no status colour. **Assumption:** the layout of the blocks is CLR-441's choice within that look.

## Reason

A provider's servers could only be seen and changed in the CLI; the runner owner must be able to see and change them on the page, without editing the config file.
