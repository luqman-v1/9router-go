### refactor(middleware): split the limit resolution out of the rate limiter

`internal/middleware/ratelimit.go` still carried the effective-limit
resolution — the global default, the key's plan and the key's own columns,
plus the precedence that decides between them — inside the limiter's state
machine.

| File | LOC | Domain |
|---|---:|---|
| `ratelimit.go` | 1378 | limiter state, window admission, FIFO queue, provider slots, IP lane, middleware |
| `ratelimit_limits.go` | 154 | effective limit set, its precedence, queue-timeout defaults |

The moved code is byte-identical and stays in the same package, so
`limitsFor`, `Defaults`, `Limits` and `EffectiveTPM` keep their behaviour,
including the rule that a concurrency cap arriving only from the operator's
global fallback does not silently acquire a queue.

Verification:

```
go build ./...
go test ./internal/middleware/... -count=1 -timeout 900s   # 200 pass
go test ./... -count=1 -timeout 1800s
go vet ./internal/middleware/...
golangci-lint run --new-from-rev=origin/main ./internal/middleware/...  # 0 issues
```

Refs #1516
