### refactor(handlers): split the dashboard routes out of router_routes.go

`internal/handlers/router_routes.go` was 593 LOC and mounted both route surfaces: the public `/v1` API (`SetupRoutes`) and the dashboard `/api` surface (`SetupDashboardRoutes`). The file's own header already names them as different decisions reviewed by different people.

| File | LOC | Domain |
|---|---:|---|
| `router_routes.go` | 237 | `SetupRoutes` — public `/v1` surface |
| `router_dashboard_routes.go` | 355 | `SetupDashboardRoutes` — dashboard `/api` surface |

The dashboard block moved verbatim (byte-identical to the original lines) within the same `handlers` package, so no caller changed and the handler tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/handlers/
go vet ./internal/handlers/
go test ./internal/handlers/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/   # 0 issues
go test ./... -count=1                  # full suite
```

Refs #1516
