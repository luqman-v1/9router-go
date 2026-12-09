### refactor(clientconfig): split the dashboard API calls out of connect.go

`internal/clientconfig/connect.go` was 629 LOC and held the CLI orchestration next to the HTTP calls it makes to the dashboard: login, key creation, server model and tier lookups, and the shared request helper. The API layer depends on the parent's option and report types, never the other way.

| File | LOC | Domain |
|---|---:|---|
| `connect.go` | 411 | CLI parse, run/reset/plan, login orchestration |
| `connect_api.go` | 218 | dashboard API: login, key, models, tool model, Claude tiers, request |

The block moved verbatim (byte-identical to the original lines) within the same `clientconfig` package, so no caller changed and the existing tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/clientconfig/
go vet ./internal/clientconfig/
go test ./internal/clientconfig/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/clientconfig/   # 0 issues
go test ./... -count=1                     # full suite
```

Refs #1516
