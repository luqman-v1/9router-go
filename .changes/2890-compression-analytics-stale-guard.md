### fix(web): discard superseded compression-analytics reads before they write

- `loadData` in `CompressionAnalyticsView` had no sequencing between the `since`-tracking effect and the 15-second auto-refresh interval: changing the period while an auto-refresh read was in flight let the older response resolve last and overwrite `stats` with the previous window's numbers, and whichever run finished first cleared the shared `loading` flag while a response was still pending.
- The read now takes a monotonic ticket from the shared `createStaleGuard()` and assigns `stats`/clears `loading` only while it is still the current read, so a stale response is discarded and a stale failure no longer raises a notification for the window the operator left.
