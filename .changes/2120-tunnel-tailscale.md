### refactor(dashboard): split the Tailscale handlers out of tunnel.go

`internal/handlers/dashboard/tunnel.go` was 627 LOC and served two tunnel backends in one file: Cloudflare (status, enable, disable, origin repair) and Tailscale (binary discovery, status probe, login, check, enable, disable). The Tailscale group only shares one symbol with the Cloudflare side: the status endpoint probes both.

| File | LOC | Domain |
|---|---:|---|
| `tunnel.go` | 353 | Cloudflare tunnel status/enable/disable, mode and safety gate, origin repair |
| `tailscale.go` | 280 | Tailscale binary/brew discovery, status probe, login, check, enable, disable |

The handlers moved verbatim (byte-identical to the original lines) within the same `dashboard` package, so routes and tests kept the same method names with no edit.

Verification:

```
go build ./internal/handlers/dashboard/
go vet ./internal/handlers/dashboard/
go test ./internal/handlers/dashboard/ -run 'Tunnel|Tailscale' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/handlers/dashboard/   # 0 issues
go test ./... -count=1                                    # full suite
```

Refs #1516
