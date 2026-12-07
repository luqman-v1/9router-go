### fix(db): bind Go bools into BOOLEAN columns so PostgreSQL stops rejecting them

Nine writes in `internal/db` sent a 0/1 integer into a column PostgreSQL declares `BOOLEAN`, so every create/update on the PG backend failed with `ERROR: column "isactive" is of type boolean but expression is of type integer (SQLSTATE 42804)` or `failed to encode args[13]: unable to encode 1 into binary format for bool (OID 16)`. SQLite stored the integer happily, so the SQLite-only suite stayed green — no repo test exercised the PostgreSQL path before this change.

Each site now binds the Go `bool` the driver already converts per engine (`true` is stored as `1` on SQLite and `TRUE` on PostgreSQL), the same shape `internal/db/apikeys_import.go`, `internal/db/guardrails.go` and `UpdateProxyPool` already use:

- `providerConnections.isActive`: `CreateProviderConnection`, `CreateProviderConnectionFull` (literal `1` in the VALUES list), `UpdateProviderConnection`, `SetConnectionStatus`
- `apiKeys.isActive`: `CreateApiKeyWithLimits` (literal `1`), `SetApiKeyStatus`
- `proxyPools.isActive`: `InsertProxyPool`
- `plans.hard_cutoff`: `CreatePlan`, `UpdatePlan` (via `boolToInt`)

`plans.hard_cutoff` reads scanned into an `int`, which cannot take a PG `bool`; both plan scanners now normalize through the existing `scanBoolAsInt` helper. `boolToInt` keeps its job for the columns both engines declare INTEGER (`apiKeys.hardCutoff`) and its comment names the columns it must never touch.

Verification:

```
go test -count=1 ./internal/db/                       # ok, 20.4s
go test -race -count=1 ./internal/db/                  # ok, 273.6s
TEST_PG_DSN=postgres://... go test -count=1 \
  -run 'TestBoolColumnBindsPGDifferential|TestBoolColumnBindingsAreBoolOnSQLite' \
  ./internal/db/                                      # 27 subtests: 9 SQLite + 9 PG + 9 bind-type
```

New `internal/db/bool_column_binds_test.go` carries a PG16 differential test (skipped when `TEST_PG_DSN` is unset) and an always-on SQLite test that records the args the driver receives; both fail on all nine sites with the fix reverted.

Refs #2047, #2048