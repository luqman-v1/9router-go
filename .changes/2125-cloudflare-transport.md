### refactor(tunnel): split the Cloudflare HTTP transport out of cloudflare_api.go

`internal/tunnel/cloudflare_api.go` was 614 LOC and held the Cloudflare REST transport next to the tunnel operations built on it: account/zone resolution, tunnel provisioning, ingress configuration and DNS routing. The transport is a closed set of helpers with no knowledge of tunnels.

| File | LOC | Domain |
|---|---:|---|
| `cloudflare_api.go` | 419 | tunnel operations: resolve ids, provision, find, mint token, ingress, DNS |
| `cloudflare_transport.go` | 195 | REST transport: envelope request, raw request, limited read, page append and listing |

The block moved verbatim (byte-identical to the original lines) within the same `tunnel` package, so no caller changed and the existing tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/tunnel/
go vet ./internal/tunnel/
go test ./internal/tunnel/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/tunnel/   # 0 issues
go test ./... -count=1               # full suite
```

Refs #1516
