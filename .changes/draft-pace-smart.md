Two combo strategies that route by the shape of the remaining window, from magpie.

## User-visible effect

Two new strategy names beside the existing ones for a combo: `pace` and `smart`. A combo that selects one of them spends the window that cannot carry its remainder forward (`pace`) or the window about to reset (`smart`). A combo that does not select them is routed exactly as it is today.

## The problem

magpie (github.com/yetone/magpie, MIT) routes a group between accounts by how much of each account's window is left:

| Mode | What it does |
| :-- | :-- |
| `smart` | Of the subscriptions with quota left, use the one that renews **soonest**, so less is wasted at the reset |
| `pace` | Use the account with the **most of its week left per hour** until it resets |

9router-go already has weighted rotation, cheapest-first cascade, sticky limits and combo budget windows, so most of that table is covered. What is not covered is routing by the shape of the remaining window.

A plan is not a flat bucket of tokens: it is a window that renews and leaves the unused part behind. Weighted routing spends every account evenly, which throws away the part of a window that was going to renew anyway, and failure routing waits for the 429 that ends it. Both leave quota the gateway already knew would be lost.

## The change

- `OrderMembersByPace` ranks members by remaining quota per hour until renewal, richest first. The per-hour figure is what makes a 5-hour window and a week-long one comparable, and it has a one-hour floor so a window renewing within the hour is not divided toward zero.
- `OrderMembersBySmart` ranks members by which window renews soonest, among those with quota left.
- Both read the provider limits the gateway already stores — `TokenQuota` for the window's size and `ContractExpiresAt` for its renewal — rather than introducing a second accounting.
- A member with no quota, no renewal timestamp, or no quota left keeps its place relative to the other windowless members. A windowless member is never dropped to the back of the chain, so a new or unconfigured connection is served exactly as today.

## Tests

- `TestOrderMembersByPace` — a short window holding most of its quota untapped leads a long window that is nearly spent.
- `TestOrderMembersBySmart` — the window renewing soonest with quota left leads.
- `TestWindowOrderingLeavesAWindowlessComboAlone` — no windows, an empty window map, and a quota without a renewal timestamp all leave the order untouched.
- `TestRemainingPerHourPinsTheComparable` — the hour floor, and that holding more quota at the same renewal is richer.
- `TestComboWindowForReadsOnlyWhatIsThere` — no quota, a configured node, and an unparseable timestamp.

One bug the tests caught while writing them: the first version scattered the ranked members back into the positions they arrived in, so the ranked order never appeared. `TestOrderMembersBySmart` is what found it.

## Upstream reference

magpie's Routing groups table in its README. MIT licensed; the two modes are named after theirs and the implementation is our own, over the accounting 9router-go already keeps.
