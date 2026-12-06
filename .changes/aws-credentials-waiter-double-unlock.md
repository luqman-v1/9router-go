### Fixed

- Re-enter the cache/inflight loop under `r.mu` when a waiting AWS profile resolver wakes up, fixing a fatal `sync: unlock of unlocked mutex` crash and unlocked map write after leader failure.
