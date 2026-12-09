### refactor(audit): split the OTLP encoding out of otlp.go

`internal/audit/otlp.go` was 590 LOC and held the exporter next to its OTLP/JSON encoding: the wire structs it emits and the builders that shape entries into them. Encoding is a pure function of an entry and a timestamp; the exporter runtime (queue, retry, post) never feeds back into it.

| File | LOC | Domain |
|---|---:|---|
| `otlp.go` | 421 | config resolution, exporter queue/retry/post |
| `otlp_encode.go` | 168 | OTLP/JSON wire types and entry encoders |

The block moved verbatim (byte-identical to the original lines) within the same `audit` package, so no caller changed and the existing audit tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/audit/
go vet ./internal/audit/
go test ./internal/audit/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/audit/   # 0 issues
go test ./... -count=1               # full suite
```

Refs #1516
