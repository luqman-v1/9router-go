### fix(usage): roll daily per-provider errors into totalErrors

- Daily-window usage stats (`7d`, `30d`, `all`, `<n>d`) now report the real error count: the daily fold already carried each provider's error count in its `byProvider` bucket, but nothing summed the buckets into `totalErrors`, so every daily response reported `totalErrors: 0`, a `totalRequests` without errors, and a success rate rounded toward 100%.
- The daily branch now counts errors the same way the sub-day (raw-history) branch does: the total is the sum of the per-provider buckets, so `totalRequests = successful + errors` and the success rate include refused calls on every window.
- Verified with `TestUsageStats_DailyWindowCountsErrors` (seeded `usageDaily` row with `{"requests":5,"errors":2}`, asserts `totalErrors=2` and `totalRequests=7`; fails on base with `totalErrors = 0, want 2`); the existing 24h success-rate and `views` tests stay green unmodified.
