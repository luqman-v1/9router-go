### refactor(translator): split the tool-name traversal out of tool_fit.go

`internal/translator/tool_fit.go` was 643 LOC and held two layers: the naming policy (max length per provider, sanitising, hashing, alias assignment) and the request traversal that visits and rewrites every place a tool name can appear. The traversal is a set of pure functions over `map[string]any` with no state.

| File | LOC | Domain |
|---|---:|---|
| `tool_fit.go` | 292 | naming policy: provider limits, sanitise, hash, alias, assignment |
| `tool_fit_traverse.go` | 352 | request traversal: visit/replace across tools, functions, messages, contents, tool_choice, input |

The block moved verbatim (byte-identical to the original lines) within the same `translator` package, so no caller changed and the translator tests run unedited.

Verification:

```
go build ./internal/translator/
go vet ./internal/translator/
go test ./internal/translator/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/translator/   # 0 issues
go test ./... -count=1                  # full suite
```

Refs #1516
