### feat(models): a live feed's own window reaches the capability chain

Ports the context-window resolver's core clause from the OmniRoute contract (`src/lib/contextWindowResolver.ts`, reference repo `diegosouzapw/OmniRoute`).

- `internal/providers/caps_token_limits.go` — a live token-limit table, read ahead of the static `providerTokenLimits` rows and republished per discovery pass, so a model the feed stops listing loses its pin (the reconciler's self-heal half, with no stored override to reconcile). The static rows keep their own table because a live publish must never overwrite this repo's own declarations.
- `internal/handlers/chat/live_catalog.go` — `publishLiveTokenLimits` at the single point every live resolver funnels through, filtered on `LimitsAuthoritative` so a resolver's estimate never outranks a declaration.

Effect: a provider's own `/models` window now answers `GetCapabilitiesDetailForModel`, so the request path's context ceiling and the published `capabilities` block stop reporting a static table's family guess. The operator's own numbers still win — a custom row's declared limits are step 1 of the chain and a manual caps override is stamped last.