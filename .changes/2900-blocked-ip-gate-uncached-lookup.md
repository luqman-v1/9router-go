### perf(db): serve the blocked-IP gate from an in-process set

- The blocked-IP gate answered every request with a SQLite SELECT for a set that changes only through `BlockIP`/`UnblockIP`; lookups are now served from an in-process set on `Repo` — one scope read per 60s TTL instead of one SELECT per request on the proxy's hot path.
- A block or unblock from the dashboard takes effect on the next request (the writers invalidate the set in-process), and the 60s TTL re-read keeps a second gateway process on the same database converging; a lookup error still fails open exactly as before.
- Verified with `TestIsIPBlocked_WarmCacheServesWithinTTL` and `TestIsIPBlocked_ExpiredCacheReReads` (warm cache does not serve a foreign kv write until the TTL re-read; fails on base with `a warm cache served a write from outside the process`), with the existing `TestBlockedIPsCRUD` and the middleware `TestEnforceBlockedIP` 403 path staying green.
