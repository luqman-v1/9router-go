### refactor(middleware): split the provider and IP scopes out of the rate limiter

`internal/middleware/ratelimit.go` still carried the limiter's two secondary
scopes — the provider slot and the per-client-IP ceiling — inside the key
admission path.

| File | LOC | Domain |
|---|---:|---|
| `ratelimit.go` | 1111 | limiter state, window admission, FIFO queue, key middleware |
| `ratelimit_provider.go` | 148 | provider-scope admission, its slot and refusal |
| `ratelimit_ip.go` | 153 | per-client-IP ceiling, its window set and refusal |

The moved code is byte-identical and stays in the same package, so
`AcquireProvider`, `ProviderSlot`, `ProviderRefusal`, `AcquireIP`, `IPLimits`
and the shared `acquireScoped` path keep their behaviour. The provider slot
and the IP slot still live in the limiter's own maps under namespaced keys, so
the three scopes keep sharing one sliding window and one FIFO queue.

Verification:

```
go build ./...
go test ./internal/middleware/... -count=1 -timeout 900s   # 200 pass
go test ./... -count=1 -timeout 1800s
go vet ./internal/middleware/...
golangci-lint run --new-from-rev=origin/main ./internal/middleware/...  # 0 issues
```

Refs #1516
