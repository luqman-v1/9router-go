### Fixed

- pg-smoke's differential `-run` list now covers every PG differential in the
  tree: `TestBoolColumnBindsPGDifferential` (#2062's bool-bind differential —
  it carries no build tag, so the SQLite unit job ran it and silently skipped
  the PostgreSQL half), and `internal/dbmigrate`'s integration-tagged import
  differential (`TestImportPreservesSeededValues`,
  `TestResetSequencesSkipsTextPrimaryKey`) — no job selected that package at
  all. The differential step now runs `./internal/db/ ./internal/dbmigrate/`
  and the list is documented as exhaustive, with the reason in the step's
  comment.

Refs #2096

