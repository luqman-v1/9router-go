### Providers: add Helbi as an API-key provider

Helbi (`api.helbi.id`) is an OpenAI-compatible aggregator with a single bearer key in front of its whole catalogue. It now appears in the dashboard's **API Key Providers** section and can serve `/v1/chat/completions` through the shared OpenAI passthrough.

- `KnownProviders["helbi"]` points at `https://api.helbi.id/v1/chat/completions` with `Authorization: Bearer`, and `executor.Register` routes the provider through `ForwardOpenAI`.
- The registry entry is `CategoryAPIKey`, using the existing `web/public/providers/helbi.svg` artwork and its `#E5336F` brand colour.
- The catalogue is fetched live rather than snapshotted: `/v1/models` answers `401` without a key, so `ModelsFetcher` and `ModelsListURL` both point at `https://api.helbi.id/v1/models`. The dashboard's "Check Latest Models"/"Sync Models" flow discovers the ids after a connection exists.
- No static model list is invented, so `/v1/models` publishes exactly what Helbi serves once the catalogue is synced; `helbi/<model>` resolves through the existing `KnownProviders` prefix path.

## Verification

- `TestKnownProviders_Helbi` pins the base URL, bearer auth, API-key category, live catalogue wiring and published prefix.
- `go test ./internal/providers/` green; `go vet` and `gofmt -s` clean.
