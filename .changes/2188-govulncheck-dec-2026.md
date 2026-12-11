### fix(deps): patch the Go 1.27.5, x/net and etree advisories govulncheck reports

CI's `govulncheck` step failed on every pull request after the December 2026 advisories were published — `main` fails the same scan on the same code, so the gate was red for the whole repository, not for one change. The scan reports 7 reachable vulnerabilities:

- `GO-2026-7052` / `GO-2026-7051` (golang.org/x/net, `net/http` and `net/http/internal/http2`): excessive CPU usage when forwarding many trailers, and the matching `net/http` advisory. Fixed in `golang.org/x/net` v0.64.0 and Go 1.27.5.
- `GO-2026-7049`, `GO-2026-7037` (`net/http`), `GO-2026-7039` (`mime/multipart`), `GO-2026-7038` (`encoding/json/v2`): fixed in Go 1.27.5.
- `GO-2026-6817` (github.com/beevik/etree): fixed in v1.7.1.

The Go toolchain moves from 1.27.4 to 1.27.5 (`go.mod` toolchain directive plus every `go-version` pin in `.github/workflows/`), `golang.org/x/net` moves to v0.64.0 (pulling `golang.org/x/crypto` to v0.60.0), and `github.com/beevik/etree` to v1.7.1. `go mod tidy` leaves `go.mod` unchanged afterwards and the patched modules stay direct requirements.

Verified: `govulncheck@v1.9.0 ./...` reports "No vulnerabilities found" on the patched tree (the same scan on `origin/main` reports 7 reachable vulnerabilities); `go build ./...` and the translator, providers, proxy, executor, chat and sso test packages pass; the opencode integration suite passes; every `CROSS_TARGETS` pair still builds with `CGO_ENABLED=0`.
