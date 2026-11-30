### Fixed

- Numeric `resets_at` / `resetsAt` (epoch seconds, epoch milliseconds, numeric string, ISO-8601) and `retry_after_ms` / `retryAfterMs` plus numeric `retry_after` retry hints are parsed by `extractRetryAfter` instead of silently decoding to `""`, so a rate-limited account is actually parked and the client gets a `Retry-After`. Past, non-finite and oversized values are still no hint; a relative hint is capped at 24h; the quota-reset forms keep priority.
