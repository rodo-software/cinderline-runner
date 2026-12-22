# Decision 2026-12-22-missed-places-wake

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem on CLR-508, answer A. Built in CLR-508.
- **Changes:** point 6 of 2026-11-26-provider-places, "a place given back unused by a poll wakes no loop".

## Decision

A project misses places when its poll is offered fewer on a limited provider than are free, because another project's poll holds them. Once no poll holds a place any more, each project that missed one on a provider that now has a free place polls at once instead of after `poll_after`. No other project is woken.

## Reason

Projects that share a provider often poll at the same moment, as a run that ends wakes them all. The first poll holds every free place, so the other project's job waited up to `poll_after` (30 seconds by default) for a place that was given back at once.

Waking every loop when a poll gives back an unused place, as CLR-508 first proposed, was rejected. An idle project never uses its places, so it would wake itself: in a test one project polled about 24,850 times in 2 seconds. Skipping only the project itself leaves two idle projects waking each other, which is why 2026-11-26-provider-places woke none. With this rule the first woken project to poll misses nothing and is not woken again, so each round wakes fewer projects.
