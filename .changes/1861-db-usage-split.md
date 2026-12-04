### refactor(db): split usage persistence, reads and aggregates

`internal/db/usage.go` was 1223 LOC mixing writes, row reads, group
aggregates and the daily-merge fold. Split along those layers:

- `usage.go` (426) — writes and request details: `InsertUsageHistory`,
  `UpsertUsageDaily`, `InsertRequestDetail`, `GetRequestDetailsPaged`,
  `GetRequestDetailByID`, `GetRequestDetailsErrorCountSince`,
  `RollupUsageHistoryBeforeDate`, `mergeDailyUsageItem`.
- `usage_read.go` (315) — row reads: the shared `usageHistoryColumns`
  projection and its named queries, `GetUsageDaily*`, `GetUsageHistory*`,
  `GetRecentUsageHistory`, and the cached-token/JSON accessors.
- `usage_group.go` (507) — aggregates: `UsageGroupRow` and its scanner,
  provider/model/client-key group reads, `FoldUsageGroupByProvider`,
  `TopUsageGroupByTokens`, cache-hit totals, model latency/TPS, and
  `GetRequestDetailPerf`.

The named SQL constants that `usage_query_plan_test.go` pins moved with their
readers, so the `EXPLAIN QUERY PLAN` contract still covers the statements the
functions actually execute.

No behavior or SQL change. Declaration set 47→47. Lint on the moved code
required the two fixes the old baseline hid in this file: four calls that used
`Query`/`QueryRow` without a context (now `QueryContext`/`QueryRowContext` with
`context.Background()`, matching the convention already used across
`internal/db`) and three unchecked `rows.Close` defers.

Refs #1516
