### refactor(executor): split the Responses handoff out of provider_opencode.go

`internal/proxy/executor/provider_opencode.go` was 617 LOC and held the main forward plus the Responses-API handoff: the one-shot and looping forwarders, the web-tool loop, body building, sending, buffered handling, and appending web results.

| File | LOC | Domain |
|---|---:|---|
| `provider_opencode.go` | 259 | main forward, inference/chat URL helpers, free-model check |
| `opencode_responses.go` | 358 | Responses handoff: forward once/loop, web loop, body, send, buffered, web calls and results |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so `opencode_zen_forward.go`, `provider_opencode_go.go` and the tests kept the same symbols with no edit. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Opencode' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                        # full suite
```

Refs #1516
