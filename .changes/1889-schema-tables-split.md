### refactor(db): split the schema declarations from the ensure engine

`internal/db/schema.go` was 898 LOC holding two things that change for
different reasons: the table/index **declarations**, and the engine that
applies them to whichever backend is configured.

| File | LOC | Domain |
|---|---:|---|
| `schema.go` | 261 | The ensure engine: `EnsureLedgerTables`, `EnsureCoreSchema`, `engineOfHandle`, `ensureSchema`, `ensureSchemaSQLite`, `EnsureAdditiveColumns`, `tableExistsOnDB`, `EnsureKeiRouterTables`, `ensureTable`, `addColumnIfMissing` |
| `schema_tables.go` | 648 | The declarations, unchanged and undivided: `tableDef`, `coreSchema`, `goOnlyColumns`, `keiRouterTables`, `usageLedgerTables`, `supersededIndexes` |

No DDL text, column definition, index name or ordering changed. Declaration
set 16→16; the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

**The declarations are deliberately not split further.** AGENTS.md §4.H
requires each engine's tables to be declared in one canonical place, and it
warns that a declaration added to only one side fails at runtime while the
other side passes CI. `coreSchema`, `keiRouterTables` and `usageLedgerTables`
are read together by the parity test (`schema_parity_test.go`) and by the
ensure loop; carving them into "users tables" and "usage tables" files would
scatter a single ordered declaration across files for no reader benefit and
raise exactly the drift risk that section is written to prevent.

The PostgreSQL side (`schema_postgres.go`) is untouched, so this cannot change
what either engine installs.

Refs #1516
