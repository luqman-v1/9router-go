### fix(web): discard superseded analytics reads before they write

- `loadStats` and `loadDetails` in `AnalyticsView` wrote their results unconditionally, so a superseded read resolving last corrupted the screen: the 5-second totals poll racing a period switch merged a previous window's numbers under the new period's heading, and two quick page clicks resolved out of order and flipped the pager back to the older page.
- Each loader now takes a monotonic ticket from a shared `createStaleGuard()` and checks it before every state write, so the last-initiated read is the one that lands; a stale failure no longer reports an error for the newer read, and the fetching/loading flags clear only for the current read.
