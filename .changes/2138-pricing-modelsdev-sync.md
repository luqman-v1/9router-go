### feat(pricing): sync list prices from models.dev daily catalog

- Extend the daily models.dev catalog sync to parse and persist per-provider
  list prices (schema v3 `prices`), keyed `<provider>:<model>` like limits.
- Add `providers.GetCatalogPricing` with provider-alias and model-spelling
  resolution, distinguishing absent price from explicit zero.
- Wire synced price into `pricing.GetPricingForModel` between the explicit
  provider override and the static tables; keep last-known-good data on
  malformed/network failure.
- Add offline tests for sync without limits, explicit zero, missing entry,
  failed-refresh retention, precedence, and fallback.
