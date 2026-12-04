### feat(providers): add SpecStream web search provider

Adds `specstream` as an API key provider for the `webSearch` service kind
(#1837). Opt-in only: no default or existing provider changes.

- `internal/providers/providers.go` registers `SearchURL` (and `BaseURL`, as
  for Brave) `https://api.specstream.ai/v1/web-search` with
  `SearchMethod: GET` and bearer auth. `internal/providers/provider_registry.go`
  carries the dashboard metadata (`CategoryAPIKey`,
  `ServiceKinds: ["webSearch"]`) as a local-only entry, since the file is
  generated from an upstream registry that has no SpecStream entry.
- `/v1/search` rebuilds the JSON body into query parameters
  (`specstreamSearchParams` in `internal/handlers/media/specstream_search.go`)
  on both the direct and the combo forward paths, the same way the Brave lane
  does, and sends no body. `q` comes from `query` (or `prompt`) through
  `sanitizeSearchQuery`; `num` from `max_results`, default 10 and capped at
  20; `country` and `language` pass through under the same names; `speed=fast`
  is always sent. Other fields (`search_type`, `time_range`, `domain_filter`)
  are not mapped and are not forwarded.
- The response is passed through as is (results under `data.sources`). On the
  direct lane an error keeps its status (401 bad key, 402 out of credit, 429
  busy) and its body byte for byte; inside a combo the error surfaces as
  `all combo models failed: upstream status <n>: <snippet>`, and a 402 or 429
  may rotate or cool down the connection first.
