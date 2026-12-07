### fix(db): port the schema probes and per-engine SQL to PostgreSQL

Six dual-engine gaps in `internal/db`, all reproduced against a live PostgreSQL 16. One root cause: the schema-probe/bootstrap layer and the per-engine SQL were written for SQLite and never ported. SQLite is the zero-config default, so every one of these passed CI while a `DATABASE_URL` install failed at runtime.

| Issue | Symptom on PostgreSQL | Fix |
|---|---|---|
| #2052 | Provider node rename: the `usageHistory`/`requestDetails` probe read `sqlite_master` (`relation "sqlite_master" does not exist`, 42P01), the transaction aborted (`current transaction is aborted`, 25P02) and history stayed under the old id | engine-aware probe in the rename transaction |
| #2053 | `HasPlansTable()` returned false and `plansTableMissing()` errored (42P01), so `ErrNoPlansTable` was unreachable and a failed plan read could not be told from a database that predates the table | one shared catalog probe |
| #2054 | PG bootstrap created the `plans` table but never inserted the default row SQLite seeds, so keys on `"default"` read as unplanned; `hard_cutoff` (BOOLEAN vs 0/1 INTEGER) also failed on write and on scan | seed the row in `schemaPostgres`; bind and scan the boolean per engine |
| #2055 | `$.anomalies[0].message` read NULL because the `json_extract` shim left the index attached to the key | shim lifts `[n]` into its own path element |
| #2058 | Audit search returned 0 rows on PG where SQLite returned every row, because SQLite's `LIKE` folds ASCII case and PG's does not | `ILIKE` on PG; ILIKE changes which stored rows match, no stored value is rewritten, so existing rows are searched exactly as they are stored, now with the case folding the operator expects |
| #2060 | `PruneUsageHistory` never ran on PG: `sqlite_master` probe (42P01), `json_each`'s value is `json` and cannot cast to an integer (42846), and the carryover upsert hit an ambiguous column reference (42702) | engine-aware probe, `jsonb_array_elements_text`, qualified upsert target |

Evidence: a differential test per site (SQLite + PG16, skipped when `TEST_PG_DSN` is unset) plus the always-on SQLite halves, proven to fail on the pre-fix tree. The `pg-smoke` job now runs them, because no repo test exercised PostgreSQL before this change — which is why all six survived CI.

Follows the in-repo engine-aware precedents rather than adding a new abstraction: `apikeys.go`'s additive-column probe, `semanticcache/persistent_store.go`'s dual-catalog probe, and the engine branches `usage_retention*.go` already carries.

Refs #2052, #2053, #2054, #2055, #2058, #2060