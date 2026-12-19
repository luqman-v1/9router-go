# /v1/models serves from cache only; live catalog discovery moves to a refresh endpoint

`/v1/models` no longer fetches provider feeds in the request path. Discovery
runs through `POST /api/models/live-catalog/refresh` (dashboard Sync) and a
daily background pass; stale entries serve immediately while refresh runs
behind. A slow or dead provider can no longer stall model discovery.

## Review round 2

- The refresh sweep skips pinned connections (upstream #782 parity): a pinned
  connection makes zero upstream calls and keeps serving its pin.
- Persisted records carry a credential/endpoint fingerprint; an edited API
  key, token or baseUrl invalidates the stored catalog until the next
  refresh.
- Keyless `opencode`/`oc` connections (NoAuth) can refresh again.
- `POST /api/models/live-catalog/refresh` reports failure (502) when the
  sweep errors or every refreshable connection failed.
- KV scope reads are served from a snapshot cache reset on write, so a cold
  `/v1/models` no longer issues one full-scope SELECT per connection.
- `InvalidateLiveCatalog` gains a persisted variant (KV delete) used by the
  dashboard model-delete paths; orphan records no longer rehydrate.
- `commandcode`/`cmc` alias parity restored in the refresh resolver.
- Dead refresh-path helpers (singleflight claims, negative cache) removed;
  skipped tests adapted to the refresh path or deleted.
