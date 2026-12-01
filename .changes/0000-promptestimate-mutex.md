### Fixed

- `promptEstimateFor` (`internal/translator/usage.go`) now takes `statesMu` before
  reading and deleting from `promptEstimates`. Both call sites run after their caller
  has released the mutex, so under concurrent streams an unlocked delete raced
  `pruneStaleStatesLocked`'s iteration of the same map into a process-fatal
  `concurrent map iteration and map write` (issue #1632, found while verifying the
  #1629 prune window).
- New regression tests: the accessor contract (seed → return once → forget) and a
  concurrent seed/prune/accessor storm that the CI race job flags red on the pre-fix
  code and green with the lock.
