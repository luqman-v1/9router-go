### refactor(middleware): split the admission core, token bucket and eviction out of the rate limiter

`internal/middleware/ratelimit.go` still carried three mechanisms in one file:
the admission core (the gate, the FIFO queue and the window arithmetic), the
token bucket, and the per-key state sweep.

| File | LOC | Domain |
|---|---:|---|
| `ratelimit.go` | 460 | limiter state, key middleware, scopes, refusals |
| `ratelimit_admission.go` | 441 | non-blocking gate, FIFO queue, window arithmetic |
| `ratelimit_tpm.go` | 148 | token-bucket charge, settlement and retry delay |
| `ratelimit_eviction.go` | 89 | per-key state bound |

The moved code is byte-identical and stays in the same package, so `Check`,
`Acquire`, `SettleTokenUsage`, `RefundTPM` and the eviction sweep keep their
behaviour. The limiter's maps are untouched by the move, so the bound on
per-key state and the shared window and queue across all three scopes are
unchanged.

Verification:

```
go build ./...
go test ./internal/middleware/... -count=1 -timeout 900s   # 200 pass
go test ./... -count=1 -timeout 1800s                       # 11149 pass
go vet ./internal/middleware/...
golangci-lint run --new-from-rev=origin/main ./internal/middleware/...  # 0 issues
```

Refs #1516
