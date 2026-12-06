### refactor(web): split the model-management domain out of ProviderDetailView

`web/src/components/connections/ProviderDetailView.svelte` was 6174 LOC, and
the model surface alone was more than a third of it: catalog/custom/alias
resolution, capability maps, thinking mode, the search/filter/batch toolbar, the
compatible-node list, the per-row probe state, the import-from-`/models`
staging panel, deprecation sync and the two model modals. None of that shares
state with the connection card, the OAuth wizard or the proxy controls.

| File | LOC | Domain |
|---|---:|---|
| `ProviderDetailView.svelte` | 4021 | Provider header, connection card, proxy/lease panels, OAuth wizard, apply-proxy and connection modals |
| `ProviderModelsSection.svelte` | 2282 | Model loading and caps, registered grid, compatible-node list, toolbar/selection, probes, import preview, deprecation sync, model modals |

No markup, handler or request changed. The Free-Pi and Freebuff banners stay in
the parent (their state is shared with the connection rows) and are passed into
the models section as snippets; `checkIsActiveSession` stays in the parent for
the same reason.

Model data is now fetched by the section itself instead of `loadData`: the
parent keeps settings, proxy pools, round-robin and per-connection quotas. This
also removes one failure coupling — a models fetch error no longer empties the
connection card's state.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/providerThinkingSelector.test.ts \
  e2e/modelImportPreview.test.ts e2e/modelImportNameConflict.test.ts \
  e2e/customModelEditDelete.test.ts e2e/modelsVisibility.test.ts \
  e2e/antigravityCheckLatestModels.test.ts   # 13 pass, 0 fail
```

Refs #1516

### refactor(web): extract the provider page's top sections

`ProviderDetailView.svelte` 4021 → 3703 LOC. Five presentational components:
`ProviderDetailHeader`, `ProviderNoticeBanners`, `CompatibleNodeCard`,
`ProviderNoAuthProxyCard`, `ProviderRiskNoticeModal`. Markup and handlers are
unchanged; the state stays in the parent because it is shared with the
connection card.

### refactor(web): split the connection card out of ProviderDetailView

`ProviderDetailView.svelte` 3703 → 2239 LOC. `ProviderConnectionsCard.svelte`
(1586) owns the tab partition, selection, one-by-one probe sweep, per-row proxy
assignment, round-robin strategy, quota polling, and the Apply Proxy and Edit
Connection modals. The card reads quotas and mirrors the round-robin setting
itself; OAuth and API-key flows stay in the parent behind callbacks.

### refactor(web): move the authorization flows into ProviderOAuthModal

`ProviderDetailView.svelte` 2239 → 702 LOC. `ProviderOAuthModal.svelte` (1609)
owns the OAuth and Freebuff state, the per-provider starters, the callback
handoff, device/codex polls and the connect modal. The parent requests a flow
through a nonce (`{kind, n}`); the modal reports authorizing state, the
risk-notice gate, the Free-Pi card and the API-key fallback through callbacks.
