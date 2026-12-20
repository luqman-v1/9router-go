### fix(promptcache): TTL sweep reaches entries stranded behind the live LRU tail

- The expired-entry sweep walked the LRU list tail-first and stopped at the
  first live entry, but `Get` moves hits to the front without refreshing
  `ExpiresAt` — an entry hit recently sat expired near the head and pinned its
  response bytes for TTL-plus-forever on an idle server. The sweep now walks
  the whole list, collecting expired elements and removing them afterwards;
  the once-per-minute cadence is unchanged.
- Pinned by `TestSweepReachesExpiredEntryBehindLiveTail` (RED on the pre-fix
  tree, GREEN here).
