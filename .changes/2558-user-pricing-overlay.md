### feat(pricing): per-user pricing overlay on the catalog (Closes #2413)

Port of the OmniRoute catalogUserPricing contract (`src/lib/catalogUserPricing.ts`
over `src/lib/db/modelPricing.ts` pricing source `user` — a sanctioned
operator-behavior reference per AGENTS.md, not upstream parity): an
operator-set price now overrides the catalog price wherever a rate is
resolved.

- `internal/pricing/user_pricing.go`: the overlay table (provider → model →
  per-1M rates) and its spec-faith lookup — the provider with a `-cn` suffix
  stripped, the model with dots folded to hyphens or its path tail, all
  case-insensitive; an all-zero row is not a price and never shadows the
  catalog rate with a free model.
- `internal/pricing/cost.go`: `GetPricingForModel` consults the overlay FIRST,
  so cost accounting and `GET /v1/models` report the same operator price (the
  spec requires the user source to beat models.dev / LiteLLM / defaults, and
  `/v1/models` to show the overridden number).
- The write surface is the settings row (`userModelPricing`, parsed in
  `internal/db/settings_parse.go`), pushed into the pricing package at boot
  (`internal/app/handlers.go`) and on every settings write
  (`internal/handlers/dashboard/settings.go`). Upstream's `PATCH /api/pricing`
  maps to the settings endpoint this fork already has; no new endpoint and no
  UI port.