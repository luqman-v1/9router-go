### refactor(executor): split the Codex event converter out of the stream handler

`internal/proxy/executor/stream.go` was 862 LOC and carried the Codex
Responses API event converter next to the stream handler that drives it.

| File | LOC | Domain |
|---|---:|---|
| `stream.go` | 333 | stream handling, upstream errors, finish chunk |
| `codex_stream_event.go` | 520 | per-stream state, one Responses event → Chat Completions chunks, usage map |

The moved code is byte-identical and stays in the same package, so
`ProcessCodexEvent`, `CodexStreamState` and `codexUsageMap` keep their
behaviour. `toolCallIndex` was dropped: it had no caller on `main` either, and
moving it into a new file turned the pre-existing debt into a lint ratchet
failure.

Verification:

```
go build ./...
go test ./internal/proxy/executor/... -count=1 -timeout 900s   # 1869 pass
go test ./... -count=1 -timeout 1800s                          # 11114 pass
go vet ./internal/proxy/executor/...
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/...  # 0 issues
```

Refs #1516
