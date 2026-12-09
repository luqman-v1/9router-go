### Fixed

- The dashboard backup/restore path rebound `isActive` through `boolToInt`,
  the SQLite 0/1 spelling, while PostgreSQL declares
  `providerConnections.isActive`, `proxyPools.isActive` and
  `apiKeys.isActive` BOOLEAN: every restore on a PostgreSQL install failed
  with SQLSTATE 42804. Those three binds now pass the Go `bool`
  (`boolValue`, same nil-defaults-true semantics as before), and
  `apiKeys.hardCutoff` — INTEGER on both engines — keeps its int bind.

Refs #2090

