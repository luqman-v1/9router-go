### fix(proxy): read a failed Responses envelope as a failure, not an answer

`DetectInbandSSEError` required a **top-level** `"error"` key. Codex's
Responses lane nests the failure:

```json
{"type":"response.failed","response":{"error":{"type":"server_is_overloaded"}}}
```

so the stream peek counted the envelope as an answer, committed the HTTP 200,
and the combo loop lost its only chance to rotate — the turn was billed and
cooled down against a model that never served it.

`inbandEnvelope` now also reads `response.error`. `{"response":null}` and a
response without an `error` member stay non-failures, so a healthy Codex turn
is never refused.

Verification:

```
go test ./internal/proxy/ -run TestDetectInbandSSEError_ResponsesNestedError   # red on base, green after
go test ./internal/proxy/ -count=1               # ok, 17.8s
gofmt -l internal/proxy/ ; go vet ./internal/proxy/   # clean
```

Closes #1969
