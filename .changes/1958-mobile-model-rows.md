Fix provider model rows on a phone-width viewport.

## User-visible effect

On a phone, each model row kept the test, copy, capabilities and disable icons
on the same line as the model id. At 353px the id chip had 40px for a 134px
string, so every row read `autocla…` and the model could not be identified
without opening it. The row now stacks the actions under the model information
below `sm`, and the visible chip drops the repeated `provider/` prefix on
mobile. The copy button still copies the full routable id, and desktop keeps the
prefix and the inline action row. No API, wire contract, or schema changes.

## The change

- `ProviderModelsSection.svelte`: a registered-provider row is a column below
  `sm` — checkbox, icon, id, name and probe error in the first block; actions in
  a second right-aligned block — and `sm:flex-row` restores the inline layout on
  desktop. The row is `w-full` on mobile so every border spans the list.
- The id chip hides the provider prefix below `sm` (`hidden sm:inline`) and uses
  the available row width (`max-w-full`, `px-1` on mobile) instead of
  `max-w-[72vw]`, so the model id itself fits. `title` and `aria-label` keep the
  full routable id, and the copy button is unchanged.
- The compatible-node row uses the same chip treatment, so the two model lists
  do not disagree about what a phone shows.
- The probe error moved into the information column and wraps, instead of
  competing with the icons for one line.

## Tests

- New `web/e2e/mobileProviderModels.test.ts` drives the real gateway at
  353×784 and asserts every visible id chip is unclipped and every row keeps
  its visible content inside its border. It fails on the base commit
  (`autoclaw/zai_auto`: `clientWidth 39`, `scrollWidth 134`) and passes after
  the change.
- `bun test src scripts` — 1175 pass.
- `make vet-svelte` — 0 unresolved identifiers, 0 errors (baseline 0).
- `go test ./web/...` — pass.
- Provider e2e subset (`mobileProviderModels`, `customModelEditDelete`,
  `autoclawProviderModels`) — 6 pass.

Before/after screenshots: `evidence/mobile-model-rows/`.
