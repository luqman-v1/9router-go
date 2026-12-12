### fix(db): add PostgreSQL usageHistory ledger indexes

- PostgreSQL now declares the same covering `usageHistory` composites SQLite uses for per-key, per-provider, and analytics reads.
- Superseded bare provider/apiKey/clientKey indexes are dropped before creation, mirroring SQLite.
- Verified with a usageHistory index-parity regression test plus the existing schema and database tests.