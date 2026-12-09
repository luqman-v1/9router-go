### refactor(mcodelease): split the lease wire framing out of mcodelease.go

`internal/proxy/executor/mcodelease/mcodelease.go` was 625 LOC and held the lease API next to the wire codec: the request/response shapes, the length-prefixed frame encode, the exchange over an established connection, the context-aware full read, and the broker error assertion. The codec is exercised against `net.Pipe` and has no platform dependence.

| File | LOC | Domain |
|---|---:|---|
| `mcodelease.go` | 481 | endpoint resolution, dial, status/lease API, manager and cache |
| `wire.go` | 147 | frame types, encode, exchange, full read, broker response assertion |

The blocks moved verbatim (byte-identical to the original lines) within the same `mcodelease` package, so no caller changed and the existing tests run unedited. `sendRequest` (dial + exchange) stays with the API because it selects the platform transport. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/proxy/executor/mcodelease/
go vet ./internal/proxy/executor/mcodelease/
go test ./internal/proxy/executor/mcodelease/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/proxy/executor/mcodelease/   # 0 issues
go test ./... -count=1                                  # full suite
```

Refs #1516
