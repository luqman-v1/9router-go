### `/v1/models` answers from cache only; live catalog discovery moved to a refresh path

- `/v1/models` no longer fetches provider feeds in the request path: a slow or
  dead provider can no longer stall model discovery. With nothing fetched yet
  the static registry answers, so a client always gets a usable catalog.
- Discovery runs through `POST /api/models/live-catalog/refresh` and a daily
  background pass. `provider` is optional ("" = every refreshable connection);
  the dashboard Sync button re-reads the catalogue through its own reconcile
  pass without a second upstream fetch per connection.
- The refresh sweep skips pinned connections (upstream #782 parity): a pinned
  connection makes zero upstream calls and keeps serving its pin.
- Persisted records carry the provider and a credential/endpoint fingerprint;
  an edited API key, token or baseUrl invalidates the stored catalog until the
  next refresh. Keyless `opencode`/`oc` connections (NoAuth) can refresh again.
- The refresh endpoint answers 502 only on a sweep-level error (database,
  cancellation) or when every refreshable connection failed; partial success
  reports 200 with per-connection counts.
- Deleting one provider's custom/derived models purges only that provider's
  persisted catalogs; sibling providers keep serving until their own next
  refresh.
- The OAuth token refresh on discovery retries only after an actual 401/403,
  not on every empty result (outage 5xx, timeouts and parse failures no longer
  burn the refresh token once per connection per sweep).
- KV scope reads are served from a snapshot cache reset on write, so a cold
  `/v1/models` no longer issues one full-scope SELECT per connection.
- `commandcode`/`cmc` alias parity restored in the refresh resolver; dead
  refresh-path helpers removed and skipped tests adapted to the refresh path.
