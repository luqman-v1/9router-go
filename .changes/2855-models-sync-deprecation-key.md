### fix(dashboard): deprecation revive dead on the sync reuse path

- Key the live-model set from the discovery-pass reuse path with
  `providers.DeprecationKey(provider, model)`, the same shape the proxy-path
  fallback (`fetchLiveModelIDs`) already used — a raw model id never matched
  `RetainLiveModels`' lookup, so a Gone badge for a model the refreshed
  catalogue still lists survived every sync with `revived: 0`.
- Regression introduced in the single-fetch reuse path of #2758; pinned by
  `TestHandleSyncProviderModels_ReviveDeprecationFromRefreshedCatalog`
  (RED on the pre-fix tree, GREEN here).
