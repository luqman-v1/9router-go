### fix(dbmigrate): reset imported sequences once, not twice

- `importTable` no longer re-runs sequence realignment after `insertChunks` already did it.
- The migrate path now issues one `setval` per imported table instead of two, matching the transaction-scoped call that remains.
- Verified with the non-PG dbmigrate suite; PG behavior is covered by the existing integration sequence test.