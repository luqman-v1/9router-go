### refactor(db): split the model-binding CRUD out of jailbreak.go

`internal/db/jailbreak.go` was 701 LOC and mixed preset CRUD with the per-model binding CRUD: reading and writing a model's preset and enabled flag, the key-scoped variant, and listing every binding. The binding group is one domain with its own kv keys and its own invalidation path.

| File | LOC | Domain |
|---|---:|---|
| `jailbreak.go` | 524 | preset/doc CRUD, usage counters, reorder, model and key deletes |
| `jailbreak_model_bindings.go` | 177 | per-model and per-key binding read/write/list |

The block moved verbatim (byte-identical to the original lines) within the same `db` package, so no caller changed and the existing jailbreak tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/db/
go vet ./internal/db/
go test ./internal/db/ -run 'Jailbreak' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/db/   # 0 issues
go test ./... -count=1                            # full suite
```

Refs #1516
