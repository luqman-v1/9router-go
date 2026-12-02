### Models page: choose what `/v1/models` publishes

- Added a **Models** dashboard page that lists every model the gateway can
  publish, grouped by publisher, and lets an operator switch each one on or off.
  A disabled model is hidden from `/v1/models` (so pickers and clients stop
  offering it) while remaining callable by id, which is the behaviour the
  existing per-provider toggle already had — this is the aggregate surface for
  it.
- Combo names are included. `/v1/models` publishes each LLM combo as a bare
  model id, so the page shows a **Combos** group and files its toggles in a
  dedicated `combos` bucket of `disabledModels`; the listing skips a disabled
  combo exactly as it skips a disabled provider model. Web-search/web-fetch
  combos stay out because they are only published under `/v1/models/web`.
- The page is one dense grouped list, not a card per provider: an install can
  carry dozens of providers and hundreds of models, so each source is a
  foldable header row (`enable/total`, status dot, `n off`) with compact model
  rows underneath. Search matches model id/name or provider name, the
  All/Enabled/Disabled filter carries live counts, and bulk enable/disable acts
  on every row the current search and filter show. Each provider header also
  carries its own enable-all/disable-all pair, and a bulk hide of more than one
  model asks for confirmation before it writes. Provider headers fold.
- The toolbar is laid out for both widths: phones get a compact search field
  and three 32px icon actions (enable shown, disable shown, refresh) on one
  line, while pointer layouts show the labelled versions beside the summary.
  Nothing overflows at 390px, and the filter chips read the same counts the
  desktop summary does.
- Added `GET /api/models/inventory`, built by the chat handler that owns the
  listing, so the page cannot drift from what `/v1/models` actually serves. It
  reports each model's disabled state, custom-model rows, a pinned
  `enabledModels` list (which replaces the catalog for that connection), the
  cached live catalog, and provider connection status. Ids already in
  `disabledModels` stay listed even when the static catalog no longer carries
  them, so a live-catalog model can be switched back on.
- Writes go through the existing `PUT /api/models/disabled/{provider}` and the
  same storage alias the provider detail page uses, so both surfaces edit one
  list. The read path resolves the stored alias, the canonical id, and the
  published model prefix, so a row written under any spelling is reflected —
  `freebuff` stores as `fb` while publishing as `freebuff`. Toggles update
  optimistically and roll back on a failed write.
- Verified with Go unit tests for the inventory (disabled state, custom rows,
  pinned `enabledModels`, storage-alias vs published prefix, combos, and a
  disabled id absent from the catalog), a dashboard test that a combos write
  records no model-health action, a listing test that a disabled combo leaves
  `/v1/models`, and a Chromium e2e test that folds a provider, switches a
  provider model and a combo off, reads both stored `disabledModels` buckets
  back, confirms the ids left `/v1/models`, reloads to prove the toggle state
  came from storage, and exercises the per-provider and toolbar bulk actions in
  both directions.
- Version bumped to `1.9.18-exp.7`.
