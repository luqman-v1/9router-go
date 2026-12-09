### refactor(dashboard): split the model and key binding handlers out of jailbreak_handler.go

`internal/handlers/dashboard/jailbreak_handler.go` was 630 LOC and served three resources: presets and their documents, per-model bindings, and per-key bindings. The model/key group is a contiguous set of seven endpoints that only touch the model-binding methods of the repo.

| File | LOC | Domain |
|---|---:|---|
| `jailbreak_handler.go` | 472 | preset/doc CRUD, excludes, explain, usage, preview, duplicate, reorder, catalog |
| `jailbreak_model_handler.go` | 169 | model and key binding endpoints (list, set, delete, key bindings) |

The block moved verbatim (byte-identical to the original lines) within the same `dashboard` package, so routes and tests kept the same method names with no edit.

Verification:

```
go build ./internal/handlers/dashboard/
go vet ./internal/handlers/dashboard/
go test ./internal/handlers/dashboard/ -run 'Jailbreak' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/dashboard/   # 0 issues
go test ./... -count=1                              # full suite
```

Refs #1516
