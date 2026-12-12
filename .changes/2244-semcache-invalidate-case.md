### fix(semanticcache): make persistent invalidation case-insensitive

- SQLite invalidation now matches the in-memory cache's case-insensitive model predicate, so an invalidated entry cannot survive on disk and rehydrate later.
- Added a real-SQLite regression test for a case-mismatched invalidate call.
- Verified with the semanticcache suite, vet, gofmt, and diff checks.