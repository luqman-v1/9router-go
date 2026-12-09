### refactor(executor): split the Qoder chat normalisation out of qoder_request.go

`internal/proxy/executor/qoder_request.go` was 599 LOC and held the pure normalisation of a chat request next to the request builder: text extraction, last-user text, the stable hash and record id, truncation, content/block normalisation, image and file helpers, model naming, and the message list. The builder consumes them and they never call it.

| File | LOC | Domain |
|---|---:|---|
| `qoder_request.go` | 169 | request builder and attachment upload |
| `qoder_request_normalize.go` | 430 | text, hash, content/block, image/file and model-name normalisation |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing Qoder tests run unedited. One `Write([]byte(fmt.Sprintf(...)))` that the lint ratchet flags only once its line moves is written as `_, _ = fmt.Fprintf(...)`, the same bytes to the same writer, as in #1977.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Qoder' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                    # full suite
```

Refs #1516
