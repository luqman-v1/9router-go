### refactor(tunnel): split the tunnel manager by enable, status, registration and config

`internal/tunnel/manager.go` was 749 LOC. The package already splits by
platform (`pid_*.go`) and by lane (`cloudflare_api.go`, `tailscale.go`,
`watchdog.go`), so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `manager.go` | 462 | The enable/disable lifecycle: `workerBaseURL` + `SetWorkerURL`/`WorkerURL`, the consts, `Options`, `TunnelStatus`, `EnableResult`, `service`, `cancelToken`, `svc`, `ErrSpawnInProgress`, `IsReconnecting`, `cancelled`, `localPort`, `Enable`, `Disable` |
| `manager_status.go` | 240 | Reporting: `Status`, `connectionState`, `diagnoseHostname`, `cloudflareRanges`, `isCloudflareIP`, `publicURL`, `normaliseDomain`, `normaliseProtocol` |
| `manager_register.go` | 73 | `registerURL` + `registerClient` — the call that tells the worker service which shortId maps to which tunnel URL |
| `manager_config.go` | 41 | `writeQuickTunnelConfig` — writes the temporary config file the child reads |

No behavior, timeout, domain rule, or URL change. Declaration set 27→27; the
non-blank line multiset is identical apart from the three extra
`package`/`import` headers.

Both platforms were built, because this file reaches `os/exec` and the
platform-specific `pid_*.go` helpers:

```
go build ./internal/tunnel/              # ok
GOOS=windows go build ./internal/tunnel/  # ok
```

`registerURL` gets its own file because it is the one call in this package that
makes an **outbound** request about an **inbound** tunnel: it has its own
client with its own timeout, and it is the only place the worker base URL is
used to write state. A reader asking "what does the worker know about us" has
one 73-line file to read.

Refs #1516
