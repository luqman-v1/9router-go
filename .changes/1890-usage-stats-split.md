### refactor(handlers): split the usage stats endpoint by response shape and helpers

`internal/handlers/usage_stats.go` was 830 LOC holding three endpoints that
share no state, plus two groups of pure helpers:

| File | LOC | Domain |
|---|---:|---|
| `usage_stats.go` | 569 | `HandleUsageStats` with its window/views types (`usagePeriod`, `resolveUsagePeriod`, `usagePeriodCount`, the five `*UsageItem` types, `UsageStatsResponse`, `maskAPIKeyForStats`, `usageStatsViews`, `parseUsageStatsViews`) |
| `usage_stats_details.go` | 174 | `detailListItem`, `HandleRequestDetails`, `detailsSince`, `newDetailListItem`, `HandleRequestDetail` |
| `usage_stats_maps.go` | 40 | `getMapInt`, `getMapInt64`, `getMapFloat` |
| `usage_stats_names.go` | 80 | `loadUsageStatsNames`, `applyUsageStatsTotals` — extracted from inside `HandleUsageStats` |

### The two extractions, and why they are safe

`HandleUsageStats` was a single closure of 380 lines. Two of its blocks were
already pure functions of their inputs:

1. **The three display-name maps** (connections, provider nodes, API keys) were
   built inline and never read again after the handler captured them. They are
   now `loadUsageStatsNames(repo)`, returning the same three maps.
2. **The totals roll-up** read only `resp.ByProvider` and wrote only `resp`
   totals. It is now `applyUsageStatsTotals(&resp)`.

Both were verified by comparing the whitespace-normalised line multisets: the
**only** semantic delta in the whole change is three `x := make(map[string]string)`
declarations becoming assignments to named return values, plus the two call
sites. Every other statement is byte-identical after indentation is removed.

Declaration set: 21 → 23 (the two extracted helpers). No behaviour, JSON field
name, or query change; no test file touched.

Refs #1516
