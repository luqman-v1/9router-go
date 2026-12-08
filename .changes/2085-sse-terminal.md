### refactor(proxy): split the SSE terminal detectors out of sse_copy.go

`internal/proxy/sse_copy.go` was 719 LOC: the streaming state machine plus the pure helpers that decide whether a `data:` line already carries a terminal frame. The helpers hold no state and touch no copier field, so they are their own unit.

| File | LOC | Domain |
|---|---:|---|
| `sse_copy.go` | 565 | `SSECopy`/`SSECopyFormat` and the `sseCopier` state machine |
| `sse_terminal.go` | 126 | terminal detection: `[DONE]` payloads, finish/tool-call/Responses tokens |

The block moved verbatim. One helper, `sseHasNonNullValue`, was already dead on `main` (declared, never called; the only other mention is a comment in `sse_test.go`), and the lint ratchet flags it once its line moves, so it is deleted with the move, as `toolCallIndex` was in #1978. `sse_test.go` is unedited.

Verification:

```
go build ./internal/proxy/
go test ./internal/proxy/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/   # 0 issues
go test ./... -count=1              # full suite
```

Refs #1516
