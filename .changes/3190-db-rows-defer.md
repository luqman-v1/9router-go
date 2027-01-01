### fix(db): close rows via defer in the reorder and rename readers
- why: manual closes on every return path only stay correct while nobody adds an early return between scans; `sqlclosecheck` flags all of them
- what: closure-scoped `defer func() { _ = rows.Close() }()` per reader (readProviderPoolOrder, renameCustomModels, renameModelAliases, the combo-models rewrite) so rows close before the Exec write loops, manual closes removed; checked `stmt.Close()` defer in the retention seeding test
- how verified: `golangci-lint run internal/db/` shows 0 sqlclosecheck findings after 4 before; `go test ./internal/db/ -count=1` green
