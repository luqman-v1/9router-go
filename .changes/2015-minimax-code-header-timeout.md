### fix(minimax): bound the MiniMax Code response-header wait per region

`minimax-code` and `minimax-code-global` can hold response headers until
generation finishes, so the global 2-minute header bound is the wrong ceiling
for them. `MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS` now overrides the wait for
both regions, falling back to `FETCH_CONNECT_TIMEOUT_MS` when unset and clamped
at 30 minutes.

- The override is applied inside the existing bounded client pools in
  `internal/handlers/chat`: the proxy pool entry is namespaced per provider only
  when an override is active, the relay wrapper carries it to its inner
  transport, and the direct (poolless) path memoizes one clone per provider +
  base client under the same `maxProxyClients` cap. No new cache, no per-request
  clone.
- `proxy.WithResponseHeaderTimeout` deep-copies the transport tree and bumps only
  `ResponseHeaderTimeout` on each `*http.Transport` leaf, so the SSRF dialer, the
  proxy resolver, the keep-alive pool and the strict / relay markers travel
  untouched and the shared transport is never mutated. An unset override, a
  non-MiniMax provider or an unknown RoundTripper returns the transport unchanged.
- Verified with synthetic delayed-header servers for both regions on the
  direct/proxy/relay paths, plus unset-passthrough and pool-reuse cases:
  `go test -race ./internal/handlers/chat/ ./internal/proxy/...`,
  `go vet`, `gofmt`.

Upstream decolua/9router@3ae3a417d6 parity.
