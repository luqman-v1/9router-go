# 2151 — feat(search): Desearch web search provider

Upstream parity: decolua/9router `99cbcc8a` (v0.5.131) — add Desearch web
search provider.

- Provider registered: `desearch` (category apikey, serviceKinds webSearch,
  color #1E4094, icon search, website desearch.ai, key console.desearch.ai).
- Known-provider lane: `https://api.desearch.ai/web`, GET search, raw
  `authorization` header.
- Search funnel: both lanes (`media_forward.go`, `media_forward_conn.go`) map
  the JSON body onto `?query=...&start=...` like the Brave/SpecStream lanes;
  offset is validated to 0-100 exactly as upstream's buildDesearchRequest.
- Key probe: GET `https://api.desearch.ai/desearch/balance` with the raw key,
  401/403 → "Invalid API key" (upstream probeDesearchApiKey).
- Wiki mention added (`wiki/providers.md`), apikey count 94 → 95.
