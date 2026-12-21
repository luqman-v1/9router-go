### perf(db): index apiKeys.lookupHash for per-request auth

- apiKeys lookup auth (`SELECT ... FROM apiKeys WHERE lookupHash = ? LIMIT 1`,
  run on every API-keyed request) full-scanned the table on both engines —
  `idx_ak_lookup` now serves it by seek, and the scan no longer grows with the
  key count (bulk imports make thousands realistic). `importLookupSecret`'s
  `WHERE lookupHash = ? OR key = ?` benefits the same way.
- Bootstrap ordering: a table's Go-only additive columns are now ensured before
  its indexes are created (`ensureTable` / `pgEnsureTable`). The first bootstrap
  over a database whose apiKeys table predated `lookupHash` — every fresh
  install included — failed with `no such column: lookupHash` once an index
  referenced the column.
