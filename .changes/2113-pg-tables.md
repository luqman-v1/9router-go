### refactor(db): split the PostgreSQL table declarations out of schema_postgres.go

`internal/db/schema_postgres.go` was 845 LOC and mixed one large block of DDL declarations with the runtime schema application. The `postgresTables` slice is pure data: every table, column and key of the PostgreSQL mirror of the SQLite schema, in one place.

| File | LOC | Domain |
|---|---:|---|
| `schema_postgres.go` | 432 | schema bootstrap, additive columns, superseded indexes, helpers |
| `schema_postgres_tables.go` | 413 | `postgresTables` DDL declarations |

The block moved verbatim (byte-identical to the original lines) within the same `db` package, so the dual-engine parity checks and schema tests run unedited.

Verification:

```
go build ./internal/db/
go vet ./internal/db/
go test ./internal/db/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/db/   # 0 issues
go test ./... -count=1            # full suite
```

Refs #1516
