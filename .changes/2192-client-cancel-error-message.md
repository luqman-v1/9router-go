### fix(chat): record readable error message on 499 client cancellations

When a client disconnected mid-stream (`context.Canceled` or
`http2: response body closed`), `extractErrorText([]byte(err.Error()))` returned
`""` because Go's error string is not JSON, so `LogFailure` fell back to
`"request failed"` in `requestDetails.response.error`.

`LogFailure` now sets `"client canceled request"` when `message == ""` and
`isClientCanceled(ctx, err)` is true, while keeping `requestDetails.status = "error"`
unchanged so diagnostic queries and existing tests keep matching.

| File | What changed |
|---|---|
| `internal/handlers/chat/usage_detail.go` | Set `"client canceled request"` fallback when `isClientCanceled(ctx, err)` is true |
| `internal/handlers/chat/logfailure_abort_test.go` | Added `TestLogFailureClientCancelUsesReadableMessage` |

Verification:

```
go vet ./internal/handlers/chat
go test -count=1 ./internal/handlers/chat -run "TestLogFailure" -v
```
