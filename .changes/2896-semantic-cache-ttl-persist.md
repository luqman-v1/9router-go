### fix(semanticcache): per-entry TTL override survives a restart

- The #2687 per-entry cache TTL lived only in memory; `ttlMs` is now a nullable
  column on `semanticCacheEntries` on both engines, written by `Put` and read
  into `Entry.TTL` by `Hydrate`, so a client that narrowed its cache lifetime
  no longer gets the global-TTL replay after a gateway restart.
- NULL keeps the historical behaviour: rows written before the column existed
  rehydrate with a zero override and expire at the global TTL.
- Pinned by `TestPersistentLRUStore_PersistsEntryTTL` (Put with TTL=1m, reopen
  the store over the same DB, Lookup must miss after 2 minutes — RED on the
  pre-fix tree, GREEN here) and `TestPersistentLRUStore_NullTTLHydratesAsGlobal`.
