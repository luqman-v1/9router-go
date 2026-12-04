### refactor(chat): split the live catalog store from the per-provider fetchers

`internal/handlers/chat/live_catalog.go` was 1071 LOC: the cache/store and
refresh machinery, the dispatch that picks a fetcher, and seven provider
fetchers in one file. The package already splits fetchers into
`live_catalog_<provider>.go`, so this completes that convention:

- `live_catalog.go` (411) — types and machinery: `LiveCapabilities`,
  `LiveModel`, the entry/store structs, `liveCatalogKey`,
  `liveCatalogCached`/`Stale`/`Store*`, `liveCatalogStartRefresh`,
  `refreshLiveCatalog`, `InvalidateLiveCatalog`, `PrewarmLiveCatalogs`,
  `resolveLiveCatalog`, `pinnedEnabledModels`.
- `live_catalog_kiro_grok.go` (330) — `fetchKiroLiveCatalog` with its
  fingerprint/region/display helpers, `fetchGrokCLILiveCatalog` with its
  headers, `parseGrokCLILiveModels`, and the shared item accessors
  (`objectEntries`, `firstNonEmptyString`, `firstPositiveInt`).
- `live_catalog_anthropic_qoder.go` (387) — `fetchClaudeLiveCatalog`,
  `fetchAnthropicLiveCatalog`, `parseAnthropicLiveModels`,
  `fetchQoderLiveCatalog` with its PSD/int/doer helpers, and
  `fetchCompatibleNodeModels` + `CompatibleNodeModelsURL`.

No behavior or signature change. Declaration set 39→39; the non-blank line
multiset differs only by the extra `package`/`import` headers plus three
checked-close fixes the lint ratchet required on the moved code.

Refs #1516
