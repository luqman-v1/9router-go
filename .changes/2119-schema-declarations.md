### refactor(db): split the schema declarations out of schema_tables.go

`internal/db/schema_tables.go` was 639 LOC and held the `coreSchema()` builder next to every static declaration it and its siblings use: the go-only columns, the KeiRouter port tables, the usage-ledger tables and superseded indexes.

| File | LOC | Domain |
|---|---:|---|
| `schema_tables.go` | 348 | `coreSchema()` builder |
| `schema_declarations.go` | 293 | static declarations: go-only columns, KeiRouter and usage-ledger tables, superseded indexes |

The declarations moved verbatim (byte-identical to the original lines, including their doc comments) within the same `db` package, so no caller changed and the schema tests run unedited.

Verification:

```
go build ./internal/db/
go vet ./internal/db/
go test ./internal/db/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/db/   # 0 issues
go test ./... -count=1            # full suite
```

Refs #1516
