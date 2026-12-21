### proxyPools writes no longer lose concurrent fields

The `proxyPools.data` blob was read-modify-written outside any transaction by
the operator's PUT, the background health check and the pool test endpoint, so
two interleaved writers silently dropped each other's fields — a health check
deactivating a dead pool reverted the operator's URL edit, and an operator save
wiped a just-recorded `lastError`. Both writers now run their read-merge-write
under an in-process mutex plus a database-level lock (`BEGIN IMMEDIATE` on
SQLite, `SELECT … FOR UPDATE` inside a transaction on PostgreSQL), mirroring
the settings pattern. `json.Marshal`/`Unmarshal` errors are no longer
discarded: a row that cannot be read or parsed is not replaced.

Verified with a gated-driver test that pins the losing interleaving: it fails
5/5 on the base commit and passes after the fix, alongside the full
`internal/db`, dashboard, chat and proxy-pool integration suites.
