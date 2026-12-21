### fix(providers): alias-keyed ProviderModels catalogs mirror their canonical twins

- Synced the 10 drifted alias lines (`vx`, `cu`, `mimo`, `gcli`, `qd`,
  `qdcn`, `qdteam`, `cbcn`, `cmc`, `gw`) to the same array their canonical id
  carries, the contract the `ProviderModels` header already states. Wildcard
  routing and the model inventory read the published alias key
  (`GetProviderModels(GetProviderAlias(providerID))`), which hits the alias
  line directly before any alias resolution, so `vx` refused
  `gemini-4-hydrogen*`/`gemini-4-argon`, `cu` refused the cursor grok family,
  `mimo` the v2.6 trio, `qd`/`qdcn`/`qdteam` `smodel`/`cmodel`, `cbcn`
  `kimi-k2.8-preview`, and `gw` the grok-4.20/image/video ids.
- `cmc`/`commandcode` drift ran the other way: upstream
  decolua/9router@60a1b365 added `google/gemini-4-carbon` and
  `claude-fable-5-2` to the Command Code registry and the cmc lane already
  published both (pinned by `TestCommandcodeCatalogCarriesFableAndCarbon`),
  so the canonical `commandcode` line gains the two ids rather than cmc
  losing them.
- `web/src/lib/models.ts` gained the ids the gateway now serves under the
  published keys: `cu` +7 grok ids, `gcli` +`grok-4.7`, `commandcode`
  +`google/gemini-4-carbon` +`claude-fable-5-2` — keeping
  `TestDashboardCatalogListsEveryRoutedModel` green.
- New invariant `TestProviderModelsAliasKeysMirrorCanonical` walks every
  `ProviderAliasMap` pair with both keys present and requires set equality,
  so the next catalog edit cannot re-open the gap.
