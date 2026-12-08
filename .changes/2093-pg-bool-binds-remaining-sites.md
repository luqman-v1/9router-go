### Fixed

- Five remaining statements bound a SQLite int into a PostgreSQL BOOLEAN
  column, so a PG install failed on the paths that kept the literal:
  the guardrail resolver's own store reads (`enabled = 1`, both the
  per-scope and the bulk read — the store `router.go` and the outbound
  guardrail actually construct), the muse deactivation
  (`SET isActive = 0 ... AND isActive = 1`), the free-pi reactivation
  (`SET isActive = 1`) and the zcode identity read (`isActive = 1`). All
  five now bind the Go bool, the pattern #2062 set and #2087 confirmed;
  `apiKeys.hardCutoff` (INTEGER on both engines) keeps its int bind.

Refs #2093

