### refactor(tunnel): split the cloudflared binary provisioning from the spawn and process lanes

`internal/tunnel/cloudflared.go` was 813 LOC. The package already splits by
platform (`cloudflared_unix.go`, `cloudflared_windows.go`, `pid_*.go`), so this
continues that layout along the three things the file actually does:

| File | LOC | Domain |
|---|---:|---|
| `cloudflared.go` | 368 | Getting the binary onto disk: the release/asset consts, `binaryName`, `BinPath`, `binDir`, `assetName`, `magicFor`, `isValidBinary`, `FindCloudflared`, `downloadMu`, `EnsureCloudflared`, `downloadBinary`, `downloadAndExtract`, `fetchToFile` |
| `cloudflared_spawn.go` | 435 | Running it and reading what it says: `SpawnOptions`, `SpawnResult`, `spawnCloudflared`, `outputTail`, `tailBuffer` + methods, `originMismatch`, `detectOriginMismatch`, `drainToLog`, `extractConnectorToken`, `isConnectorToken`, `buildArgs`, `quickTunnelTimeout`, `awaitQuickTunnelURL`, `watchURLChange`, `extractQuickTunnelURL` |
| `cloudflared_process.go` | 61 | `Kill`, `IsRunning`, `killProcess` |

No behavior, URL, timeout, regex, or CLI-argument change. Declaration set
34→34; the non-blank line multiset is identical apart from the two extra
`package`/`import` headers.

Both platforms were built, because this file reaches `exec`, `syscall` and the
platform-specific `cloudflared_unix.go`/`cloudflared_windows.go` helpers:
`go build ./internal/tunnel/` and `GOOS=windows go build ./internal/tunnel/`
both succeed.

`spawnCloudflared` keeps its subprocess and its output tail in one file
deliberately: the `tailBuffer` exists only to hold the last 32 KiB a failed
spawn printed, and `detectOriginMismatch` reads exactly that text. A separate
"buffer" file would put the writer and its only reader apart for no gain.

Refs #1516
