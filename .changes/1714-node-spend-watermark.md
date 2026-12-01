### perf(db): read a quota node's token spend incrementally

- `ProviderTokenUsage` (`internal/db/provider_quota.go`) re-summed a node's whole
  `usageHistory` on every read. The chat dispatch gate calls it on every request of
  a node carrying a `tokenQuota`, and the dashboard node list calls it once per node
  per poll, so the cost grew with the ledger instead of the traffic. On the
  profiling rig (real gateway, real SQLite, the repo's mock upstream, 50 workers x
  20000 streamed requests) it was 61.1 s of 97.4 s total CPU (62.8%) — the largest
  single cost in the request path — and the gateway served 274.3 RPS (p99 465 ms)
  on the 18k-row ledger.
- The read now keeps a per-node base (reset mark, carried spend, watermark row id)
  and sums only the rows appended past the watermark through `idx_uh_prov_tok`.
  The ledger stays the only truth — no counter is written anywhere — and a quota
  reset or a retention prune changes the base's key, so both re-derive it. A
  bounded `nodeSpendCacheTTL` (5 s) self-heals any drift this package cannot see.
- Same rig after the change: 904 RPS (p99 201 ms) on a larger ledger, 20000/20000
  successes. A 20k-row ledger reads in 32.6 us warm against 16.1 ms for the old
  full re-sum (`BenchmarkProviderTokenUsage` / `...ColdRebuild`).
- New regression tests: exactness against a reference ledger sum across the whole
  life cycle (cold read, appends, quiet intervals, reset, prune, a prune that
  removes rows above the watermark, unknown node), a NULL reset mark reading as
  never-reset, a TTL-cadence test that heals an out-of-band row deletion within
  one interval, the bounded cache map, concurrent readers and writers, and the
  two benchmarks.