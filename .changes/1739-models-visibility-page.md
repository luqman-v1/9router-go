### Models page: choose what `/v1/models` publishes

- Added a **Models** dashboard page that lists every model the gateway can
  publish, grouped by provider, and lets an operator switch each one on or off.
  A disabled model is hidden from `/v1/models` (so pickers and clients stop
  offering it) while remaining callable by id, which is the behaviour the
  existing per-provider toggle already had — this is the aggregate surface for
  it.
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
- Added search, enabled/disabled filtering, bulk enable/disable over the shown
  rows, and per-provider counters.
- Verified with Go unit tests for the inventory (disabled state, custom rows,
  pinned `enabledModels`, storage-alias vs published prefix, and a disabled id
  absent from the catalog) and a Chromium e2e test that switches a model off,
  reads the stored `disabledModels` row back, confirms the id left `/v1/models`,
  and reloads to prove the toggle state came from storage.
- Version bumped to `1.9.18-exp.7`.
