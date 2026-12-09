### refactor(executor): split the Claude hosted-web lane out of opencode_hosted_web.go

`internal/proxy/executor/opencode_hosted_web.go` was 813 LOC and carried two wire lanes: the OpenAI-shaped hosted-web turn and the Claude-shaped one that converts the upstream Claude stream back to the client's shape. The Claude lane only depends on the shared plan/call/execution helpers, so it moves to its own file.

| File | LOC | Domain |
|---|---:|---|
| `opencode_hosted_web.go` | 503 | hosted plan, call parsing, execution, OpenAI-shaped turn |
| `opencode_claude_web.go` | 324 | Claude-shaped turn: result append, JSON→SSE, completion→Claude SSE, buffered round, raw serve |

The block moved verbatim (byte-identical to the original lines) and only the `translator` import followed it; every symbol stays package-private in the same `executor` package, so no caller or test changed. `opencode_hosted_web_test.go` runs unedited.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                        # full suite
```

Refs #1516
