### refactor(executor): split the response delivery out of openai.go

`internal/proxy/executor/openai.go` was 654 LOC and held the request path plus the response delivery layer: the SSE stream loop, usage capture, the JSON response writer and frame splitting. Delivery is downstream of the request and is exercised on its own by the stream tests.

| File | LOC | Domain |
|---|---:|---|
| `openai.go` | 257 | stream sniffing, tool-name alias, `ForwardOpenAI` |
| `openai_response.go` | 401 | SSE/JSON delivery: stream loop, usage capture, JSON writer, data frames |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing stream tests run unedited. Six writes that the lint ratchet flags only once their lines move were made explicit with the repo's `_, _ =` / `_ =` idiom, exactly as in #1977; behavior is unchanged.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'OpenAI|SSE' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                        # full suite
```

Refs #1516
