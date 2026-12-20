### perf(usage): read connection names outside the tracker lock, cached on a 30s TTL

- `buildPayloadLocked` ran `repo.GetProviderConnections` — a full-table SQLite
  read with per-row hydration — under `t.mu.RLock` on every 50ms debounce tick
  and every `GetActiveState` call, stalling every counter writer behind the
  query.
- The read now runs before the lock is taken and is served from a cache that
  re-reads at most once per 30s (mirroring webhook's settings cache);
  `buildPayloadLocked` takes the ready-made connection-name map.
- Dashboard connection saves (`UpdateProviderConnection` and the
  `SetConnectionStatus` fast path) invalidate the cache immediately, so renames
  reach the usage stream without waiting for the TTL window.
- TrackPending latency under concurrent readers dropped 203µs → 6.8µs per op;
  pinned by new tests covering the sleeping-read case, TTL staleness/expiry and
  save invalidation over a real SQLite repo.
