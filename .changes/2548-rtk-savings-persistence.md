### tokensaver: persist RTK savings stats (totals + per filter)

- RTK savings no longer stop at the console log: each compression run persists its per-filter breakdown (`compressionAnalytics.rtkCategoryCounts`, additive on both engines) beside the totals the row already carried.
- New `CompressionAnalyticsSummary.ByRTKCategory` reports count, tokens saved and compressed outputs per RTK filter over the selected window, so the dashboard can answer which filters earn the savings.
- Operator behaviour ported from 9router-pro v0.5.104-pro.3 (persist estimated tokens saved, requests compressed, per-filter counters).
