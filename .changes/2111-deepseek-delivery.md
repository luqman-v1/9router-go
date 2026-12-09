### refactor(executor): split the DeepSeek stream delivery out of deepseek_web.go

`internal/proxy/executor/deepseek_web.go` was 692 LOC and held the forward orchestration plus the whole delivery layer: streaming to the client, abort reporting, collecting a buffered response, draining, enforcement parsing and the failure constructors. Delivery runs after the upstream call and is exercised by the DeepSeek stream tests.

| File | LOC | Domain |
|---|---:|---|
| `deepseek_web.go` | 429 | fingerprint, forward orchestration, turn prompt, session acquire/settle/abandon, base URL, history window |
| `deepseek_web_delivery.go` | 263 | stream/collect to client, abort report, drain, enforcement, response id, failure constructors |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing DeepSeek tests run unedited. One `defer hw.Close()` that the lint ratchet flags only once its line moves uses the repo's explicit `_ =` idiom, as in #1977; behavior is unchanged. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'DeepSeek' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                      # full suite
```

Refs #1516
