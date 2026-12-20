### fix(db): settings saves no longer drop another writer's keys

- The settings read-merge-write cycle holds a database-level write lock for
  its full read-merge-write: `BEGIN IMMEDIATE` on SQLite (the rotation.go
  connection pattern), `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE` on
  PostgreSQL — the table lock rather than `SELECT ... FOR UPDATE`, which
  locks nothing when the settings row is missing and lets two first-writers
  interleave. `settingsWriteMu` stays for the intra-process case.
- Two processes sharing one database (or the gateway and a second dashboard
  writer) that saved settings at the same time read the same blob and each
  wrote back only its own keys, silently dropping the other writer's routing
  strategies, overrides or budgets.
- Pinned by the deterministic cross-process differential
  `TestUpdateSettingsCrossProcessWritesMerge` (the second process's lock
  attempt lands mid-cycle before the fix, is rejected after it; both engines;
  RED on the pre-fix tree, GREEN here).
