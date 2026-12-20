### fix(db): rotation stamps reach the rows on PostgreSQL

- `stampConnection` branched on `engineOf(r.db)`: SQLite keeps the
  `BEGIN IMMEDIATE` connection pattern; the PostgreSQL path opens a
  transaction and takes `LOCK TABLE providerConnections IN SHARE ROW
  EXCLUSIVE MODE` before reading `MAX(lastUsedAt)` — `BEGIN IMMEDIATE`'s twin,
  since aggregates cannot take `FOR UPDATE` and a one-row lock would not
  serialise two stampers updating different rows.
- On PostgreSQL every `TouchConnectionRotation` (chat round-robin pick) and
  `UpdateConnectionLastUsed` (media success paths) had failed with
  `syntax error at or near "IMMEDIATE"`, so the stamps lived only in process
  memory and did not survive a restart, contradicting the function's own
  contract.
- Pinned by the pgprobe-style differential
  `TestStampConnectionPostgresOrdersAndPersists` (RED on the pre-fix tree
  against a live PG16, GREEN after; SQLite ordering tests unchanged and
  green).
