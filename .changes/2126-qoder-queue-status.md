### refactor(executor): split the Qoder queue status path out of qoder_queue.go

`internal/proxy/executor/qoder_queue.go` was 611 LOC and mixed the pure parsing helpers for Qoder's queue envelopes with the network path that peeks a frame, queries the queue status and finishes the turn. The status path is downstream of the parsers and never feeds back into them.

| File | LOC | Domain |
|---|---:|---|
| `qoder_queue.go` | 362 | machine-id derivation, JSON walking, envelope/queue-info parsing, delay and wait bounds |
| `qoder_queue_status.go` | 249 | first-frame peek, status query/fetch, turn finish, ready/says formatting |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing Qoder tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Qoder' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                    # full suite
```

Refs #1516
