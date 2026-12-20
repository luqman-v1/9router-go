### fix(proxy): strip stale opencodeStableOrder duplicates on re-mint and expire

- The stable-OpenCode-session re-mint path appended the key to
  `opencodeStableOrder` a second time, so the FIFO accumulated duplicates and
  lazy eviction deleted a LIVE stable session through a stale duplicate —
  the hottest connections re-minted in a loop and burned the per-session
  upstream quota budget the cache exists to protect.
- `removeOrder(key)` now strips every occurrence of the key before the
  re-append, and `ExpireStableOpenCodeSession` uses it instead of removing
  only the first match, so the order holds each live key exactly once.
- Pinned by `TestStableOpenCodeSessionIDReMintKeepsSingleOrderEntry`, which
  fails on the old code (duplicate order entries, live entry evicted) and
  passes after (single order entry, the stable session survives the churn).
