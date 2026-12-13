### feat(minimax): MiniMax-M4 on the API-key lane + live model discovery

Port of upstream decolua/9router `7bf4dac6` and `bf0ad380a`.

- **MiniMax-M4 joins the direct API-key catalogues** (`minimax`, `minimax-cn`) with its published 1M context window, 262144 output cap and API pricing, and keeps `output_config.effort` on both the translated and passthrough Claude lanes while older MiniMax models still drop it.
- **Live discovery merges both authenticated feeds** (OpenAI + Anthropic shapes) over the static registry, caches per credential (10 minutes when both answer, 30 seconds otherwise, keeping the surviving feed's list on a partial refresh), and falls back to the static list with a warning when both fail.
- **A discovered model's limits come from MiniMax itself**: feed-stated windows register ahead of the synced catalog and the substring floor, and the synced catalog lookup for an unregistered MiniMax id never borrows another provider's numbers.
- **`MiniMax-M3.1-Flash` joins the static catalogue** and the `minimax` registry declares `passthroughModels`, so any other id the account actually has is accepted.

Verified: `go test ./internal/providers/ ./internal/pricing/ ./internal/proxy/executor/ ./internal/handlers/chat/ ./internal/handlers/dashboard/ -run 'MiniMax|M4|LiveCatalog|WithModelCapabilities|StripMinimax|ProviderTokenLimits' -count=1` green. New coverage mirrors upstream's `minimax-m4-api-key.test.js` and `minimax-live-models.test.js`: M4 limits/levels/pricing, dual-feed merge + cache + partial-refresh, dashboard fallback with warning, and the catalog-limits guard.
