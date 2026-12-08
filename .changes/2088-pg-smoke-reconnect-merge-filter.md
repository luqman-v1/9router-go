### Fixed

- pg-smoke's differential `-run` filter now names
  `TestPGReconnectMergeGuardedUpdate`, the PostgreSQL reproducer #2027 added for
  the reconnect merge's guarded write. An integration-tagged test no CI job
  selects is a test nothing runs, and that file is the engine-differential
  proof for the guarded UPDATE (identity guard, sealed-column pinning).

