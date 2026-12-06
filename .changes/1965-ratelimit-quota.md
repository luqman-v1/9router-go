### refactor(middleware): split quota and budget enforcement out of the rate limiter

`internal/middleware/ratelimit.go` was 1833 LOC and carried the limiter's core
state machine next to its spend-side surface: the lifetime token quota, the
per-period budget, the TPM reservation/settle plumbing, and the remaining
headroom headers.

| File | LOC | Domain |
|---|---:|---|
| `ratelimit.go` | 1515 | limiter state, window admission, FIFO queue, provider slots, IP lane, HTTP middleware |
| `ratelimit_quota.go` | 341 | lifetime quota, period budget, TPM reservation/settlement, headroom reporting |

The 313 moved lines are byte-identical, in the same package. No signature,
status code, header name or error type changes: the refusals still answer 429
`insufficient_quota` for the lifetime quota, 402 for the period budget, and the
admitted path writes the same `X-RateLimit-*` vocabulary.

Verification:

```
go build ./...
go test ./internal/middleware/... -count=1   # 200 pass
go test ./... -count=1 -timeout 1800s        # 11137 pass, 80 packages
go vet ./internal/middleware/...
```

Refs #1516
