### refactor(executor): split the DeepSeek access-token cache out of deepseek_web_client.go

`internal/proxy/executor/deepseek_web_client.go` was 667 LOC: the web turn client, its envelopes and errors, the PoW solver, and the bounded access-token cache. The cache is a self-contained unit with one job and its own concurrency.

| File | LOC | Domain |
|---|---:|---|
| `deepseek_web_client.go` | 600 | turn client, headers, envelopes, PoW, completion |
| `deepseek_web_tokens.go` | 74 | userToken → access token cache with TTL and bounded eviction |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing DeepSeek tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'DeepSeek' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                      # full suite
```

Refs #1516
