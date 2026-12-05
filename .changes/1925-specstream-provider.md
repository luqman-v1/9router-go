Add SpecStream as a web search provider behind the gateway.

## User-visible effect

A SpecStream API key can now be selected as a connection for the webSearch
service kind and used in a webSearch combo. Nothing changes for any existing
provider: no existing `/v1/*` request, SSE shape, dashboard endpoint or schema is
touched, and no default is altered.

## The change

- `specstream` in the provider registry (`internal/providers`): display metadata
  with `webSearch` as its only service kind, and a `KnownProviders` entry whose
  `SearchURL` is `https://api.specstream.ai/v1/web-search` with
  `SearchMethod: GET` and bearer auth.
- `internal/handlers/media/specstream_search.go`: SpecStream's search is a GET
  whose parameters live in the query string, so the gateway's `/v1/search` JSON
  body is mapped onto `q` and `num` and no body is sent — the same shape the
  Brave lane already uses, because SpecStream answers an unreadable request when
  handed a POST body.
- Both search forward paths (the connection lane and the combo lane) route
  `specstream` through that builder, gated exactly like Brave on the provider id
  and `SearchMethod == "GET"`.

Two differences from the Brave lane come from SpecStream's own contract: the
result count is `num` rather than `count`, and `speed` is SpecStream's own knob,
forwarded when the body carries one. `country` and `language` are deliberately
**not** forwarded — SpecStream's API does not accept them, and an unknown
parameter is refused upstream rather than ignored.

The response is passed through untouched: results sit under `data.sources`, and
errors keep their own status (401 bad key, 402 out of credit, 429 busy) and
`error.message`, which is what the issue asks for.

## Tests

- `TestSpecStreamSearchParams*` — the query string SpecStream reads, the `num`
  default of 5 and its cap at 20, `speed` forwarding, the prompt fallback, the
  400 for an unusable query, and the preservation of parameters a base URL
  already carries.
- `TestSpecStreamIsDiscoverableAsAWebSearchProvider` — the registry half, so a
  regression that drops the provider from the catalog fails a test rather than
  silently removing the provider from the dashboard.
