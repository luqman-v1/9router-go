### refactor(executor): split the Qoder attachment wire helpers out of qoder_attachments.go

`internal/proxy/executor/qoder_attachments.go` was 632 LOC and held two layers: the byte-level wire helpers (mime detection, base64 size, stub text, multipart body, upload-response URL) and the rewrite orchestration that walks messages and uploads images. The wire helpers are pure and stateless.

| File | LOC | Domain |
|---|---:|---|
| `qoder_attachments.go` | 511 | upload plumbing and the message rewrite orchestration |
| `qoder_attachments_wire.go` | 127 | mime/base64/multipart/upload-response helpers and their limits |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed; `qoder_attachments_test.go` runs unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Qoder' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                    # full suite
```

Refs #1516
