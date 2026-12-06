### refactor(providers): split the token-limit resolver out of the capability shape

`internal/providers/capabilities.go` was 710 LOC and carried the token-limit
lookup — the cache, the provider-qualified declarations, the canonical fallback
and the substring table — inside the capability shape it accompanies.

| File | LOC | Domain |
|---|---:|---|
| `capabilities.go` | 589 | capability shape, fallback chain, detail and combo aggregation |
| `caps_token_limits.go` | 134 | context window and max-output resolution, its cache and lookup chain |

The moved code is byte-identical and stays in the same package, so
`GetModelTokenLimits` and the resolution order (provider declaration → canonical
static entry → substring table) are unchanged.

Verification:

```
go build ./...
go test ./internal/providers/... -count=1 -timeout 900s   # 1174 pass
go test ./... -count=1 -timeout 1800s                      # 11133 pass
go vet ./internal/providers/...
golangci-lint run --new-from-rev=origin/main ./internal/providers/...  # 0 issues
```

Refs #1516
