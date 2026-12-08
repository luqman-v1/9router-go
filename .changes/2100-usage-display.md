### refactor(handlers): split the usage presentation helpers out of usage_window_cache.go

`internal/handlers/usage_window_cache.go` was 690 LOC and held the incremental raw-history aggregate next to the presentation layer that shapes it into a `UsageStatsResponse`. The presentation helpers only read an aggregate and the name maps; the cache itself is untouched by them.

| File | LOC | Domain |
|---|---:|---|
| `usage_window_cache.go` | 549 | raw aggregate, window shapes, incremental fold/unfold and cache |
| `usage_window_display.go` | 147 | provider/account/key display names and response projection |

The block moved verbatim (byte-identical to the original lines) within the same `handlers` package, so `usage_stats.go` and the endpoint tests kept the same symbols with no edit.

Verification:

```
go build ./internal/handlers/
go vet ./internal/handlers/
go test ./internal/handlers/ -run 'Usage' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/   # 0 issues
go test ./... -count=1                              # full suite
```

Refs #1516
