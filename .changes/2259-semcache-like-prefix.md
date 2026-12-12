### fix(semanticcache): escape invalidation prefixes for LIKE

- Semantic-cache invalidation now treats an operator-supplied key prefix literally instead of as a SQL `LIKE` wildcard pattern.
- Added a real-SQLite regression test proving `ab_` no longer deletes `abc1`.
- Verified with the semanticcache suite.