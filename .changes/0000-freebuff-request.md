### refactor(executor): split the Freebuff session request out of freebuff_session.go

`internal/proxy/executor/freebuff_session.go` was 625 LOC and held the lease and session cache next to the code that actually requests a session from the upstream: the advisory-locked request, the POST, and the refusal-to-error mapping (model locked, country blocked, third-party limit).

| File | LOC | Domain |
|---|---:|---|
| `freebuff_session.go` | 345 | lease key/TTL, session cache, proxy refusal, release, model switch |
| `freebuff_request.go` | 279 | session request (advisory lock, POST) and refusal-to-error mapping |

The block moved verbatim (byte-identical to the original lines) within the same `executor` package, so no caller changed and the existing Freebuff tests run unedited. One `defer resp.Body.Close()` that the lint ratchet flags only once its line moves uses the repo's explicit `_ =` idiom, as in #1977; behavior is unchanged. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/
go vet ./internal/proxy/executor/
go test ./internal/proxy/executor/ -run 'Freebuff' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/   # 0 issues
go test ./... -count=1                                      # full suite
```

Refs #1516
