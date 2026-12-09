### refactor(executor): split the Claude message normalisation out of provider_claude_messages.go

`internal/proxy/executor/provider_claude_messages.go` was 603 LOC and held the entry points that adapt a request to the Messages API next to the normalisation helpers they call: thinking/sampling enforcement, tool and tool-choice conversion, parallel-tool suppression, and tool-id sanitising.

| File | LOC | Domain |
|---|---:|---|
| `provider_claude_messages.go` | 370 | entry points: `EnsureClaudeMessages*`, message conversion, max-tokens, cleanup |
| `claude_messages_normalize.go` | 233 | thinking sampling, tool/tool-choice conversion, strict flags, id sanitising |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing Claude tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Claude' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                      # full suite
```

Refs #1516
