### refactor(providers): split the capability detail surface out of capabilities.go

`internal/providers/capabilities.go` was 593 LOC and held two surfaces: the plain `GetCapabilitiesForModel` resolution, and the richer detail surface (`CapabilitiesDetail`, combo aggregation, and the dashboard-facing detail lookup with its custom-model overlay).

| File | LOC | Domain |
|---|---:|---|
| `capabilities.go` | 347 | `Capabilities` shape, static resolution, merge |
| `caps_detail.go` | 246 | detail/combo types, aggregation, detail lookup, custom overlay |

The detail block moved verbatim (byte-identical to the original lines) within the same `providers` package, so no caller changed and the provider tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/providers/
go vet ./internal/providers/
go test ./internal/providers/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/providers/   # 0 issues
go test ./... -count=1                   # full suite
```

Refs #1516
