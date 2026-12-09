### refactor(acp/agy): split the command and environment helpers out of turn.go

`internal/acp/agy/turn.go` was 648 LOC and held the pooled/cold turn loop and streaming next to the process helpers that build the CLI invocation: binary resolution, the command line, and environment-key handling. The helpers are independent of the streaming state.

| File | LOC | Domain |
|---|---:|---|
| `turn.go` | 572 | run/pool/cold turn, model select, prompt streaming, diagnostics, error classification |
| `turn_command.go` | 86 | binary resolution, command construction, env key match/removal |

The block moved verbatim (byte-identical to the original lines) within the same `agy` package, so `pool.go` and `client_test.go` kept the same symbols with no edit. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/acp/agy/
go vet ./internal/acp/agy/
go test ./internal/acp/agy/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/acp/agy/   # 0 issues
go test ./... -count=1                # full suite
```

Refs #1516
