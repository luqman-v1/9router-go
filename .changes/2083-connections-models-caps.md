### refactor(dashboard): split the model-capability enrichment out of connections_models.go

`internal/handlers/dashboard/connections_models.go` was 806 LOC and mixed the provider-by-provider discovery chain with the pure enrichment that normalises live catalogues. The enrichment is its own unit: it reads the capability tables and writes the picker fields, with no HTTP or connection state.

| File | LOC | Domain |
|---|---:|---|
| `connections_models.go` | 723 | connection model discovery per provider, session-error rewrite, Cline free tier |
| `connections_models_caps.go` | 83 | catalogue normalisation: capability enrichment and id/field helpers |

The block moved verbatim (byte-identical to the original lines) into the same `dashboard` package, so no caller or test changed; `connection_models_caps_test.go` runs unedited against the same symbols.

Verification:

```
go build ./internal/handlers/dashboard/
go test ./internal/handlers/dashboard/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/dashboard/   # 0 issues
go test ./... -count=1                            # full suite
```

Refs #1516
