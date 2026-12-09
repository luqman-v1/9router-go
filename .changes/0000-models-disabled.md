### refactor(dashboard): split the disabled-model and alias handlers out of models.go

`internal/handlers/dashboard/models.go` was 594 LOC and served three resources: custom models, disabled models, and model aliases. The disabled/alias group owns its row helper and its store helpers; only the custom-model delete path calls into it.

| File | LOC | Domain |
|---|---:|---|
| `models.go` | 284 | custom models: list, save, delete, provider bulk delete |
| `models_disabled.go` | 309 | custom-row helper, disabled-model endpoints, alias endpoints |

The block moved verbatim (byte-identical to the original lines) within the same `dashboard` package, so routes and tests kept the same method names with no edit. Two `defer r.Body.Close()` lines that the lint ratchet flags only once their lines move use the repo's explicit `_ =` idiom, as in #1977; behavior is unchanged.

Verification:

```
go build ./internal/handlers/dashboard/
go vet ./internal/handlers/dashboard/
go test ./internal/handlers/dashboard/ -run 'Model' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/dashboard/   # 0 issues
go test ./... -count=1                                        # full suite
```

Refs #1516
