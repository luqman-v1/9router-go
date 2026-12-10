### refactor(proxy): split the zero-content probe out of empty_success.go

`internal/proxy/empty_success.go` was 588 LOC and held two concerns: classifying an unusable 200 body (HTML error page, `{"error": …}` envelope, empty event stream) and the zero-content probe that turns a 2xx JSON body with no usable content into `ZeroContentError`.

| File | LOC | Domain |
|---|---:|---|
| `empty_success.go` | 308 | upstream-failure classification: status/message extraction, body kind |
| `empty_success_zerocontent.go` | 279 | one-shot zero-content detection (`ZeroContentError`), context arming, probe helpers |

The probe block moved verbatim (byte-identical to the original lines) within the same `proxy` package, so no caller changed and the proxy tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/
go vet ./internal/proxy/
go test ./internal/proxy/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/   # 0 issues
go test ./... -count=1               # full suite
```

Refs #1516
