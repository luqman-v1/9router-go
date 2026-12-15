### fix(pricing): price Codex [1m]/-review variants, add GPT-6.2/6.3 rates and long-context tiers

- Suffix fallback in `internal/pricing/cost.go`: `GetPricingForModel` resolves the exact id first, then tries a suffix-stripped base — `[1m]` stripped case-insensitively, and Codex `-review` stripped only for bare `codex`/`cx` ids, excluding `codex-auto-review` and vendor-prefixed (containing `/`) ids. The free namespace still prices at `$0` (`IsFreeModel` before the strip), and `catalogBaseID` is untouched so `GetCatalogLimits` keeps distinct `272K` vs `872K` windows for `[1m]` vs base.
- `LongContextPricing` (`Threshold` plus per-1M input/output/cached/reasoning/cache-creation rates) added to `ModelPricing` in `internal/pricing/cost.go`; `CalculateCost` switches to the tier only when `PromptTokens > Threshold` (strictly greater), filling a partial tier from the standard rates like upstream's `{ ...pricing, ...longContext }`.
- `SyncedLongContextPricing` (`long_context`) added to `SyncedModelPricing` in `internal/providers/catalog_sync.go`, extracted from `models.dev` `cost.tiers` (first entry with `type == "context"` and positive size plus input/output) and surfaced through `syncedPricingToModel`.
- Static fallback updates in `internal/pricing/tables.go`: added `gpt-6.3-astra`, `gpt-6.2-astra`, and `gpt-6.2-sol` from `decolua/9router@07f4f3acf`; added `LongContext` tiers on `claude-haiku-5-5` (`>100K`, `decolua/9router@f87e3d0b2`) and on the GPT-6.x models (`>272K`, `developers.openai.com/api/docs/pricing`).

```
Verification: go test -count=1 ./internal/pricing/... ./internal/providers/... ./internal/handlers/chat/... ok; gofmt -s clean; go vet ./... clean (with gitignored web/dist stub); git diff --check clean; all six CROSS_TARGETS CGO_ENABLED=0 builds OK (linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64, android/arm64); golangci-lint not installed.
```

Upstream reference: decolua/9router@07f4f3acf, decolua/9router@f87e3d0b2

Refs #2574