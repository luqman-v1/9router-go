### fix(dashboard): key daily usage chart buckets and family range in UTC

- Daily chart buckets are now anchored on the UTC day, matching the UTC-keyed usageDaily rollup.
- The per-family history range starts at UTC midnight of the first bucket, so the first day's families are no longer dropped.
- Verified with a non-UTC regression test plus the existing usage chart and dashboard suites.