### refactor(db): split compression analytics types and the backfill path

`internal/db/compression_analytics.go` was 964 LOC holding the public types,
the two independent read paths, and the write path. Split along those seams:

- `compression_analytics.go` (469) — write + live table read:
  `InsertCompressionAnalytics`, `GetCompressionAnalyticsSummary`, the window
  predicate/args helpers, the group-capping helpers, and
  `queryCompressionAnalyticsTable`.
- `compression_analytics_backfill.go` (388) — the historical path:
  `queryUsageHistoryBackfill`, `BackfillCompressionAnalytics`,
  `classifyHistoricalMode`.
- `compression_analytics_types.go` (136) — the payload types
  (`CompressionModeStats`, … `CompressionAnalyticsRecord`),
  `maxBreakdownGroups`, and `dropCount`.

No behavior, SQL text, or exported-type change. Declaration set 20→20; the
non-blank line multiset differs only by the extra `package`/`import` headers.

Refs #1516
