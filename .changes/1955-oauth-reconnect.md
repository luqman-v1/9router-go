### fix(oauth): server-issue single-use state binding for OAuth reconnect

On top of the merged reconnect-in-place feature (#2027), bind every reconnect
flow to a server-issued, single-use state so a client-supplied `?state=` can no
longer select which connection row a reconnect targets.

- `internal/handlers/oauth/callback.go`: add `reconnect map[string]reconnectFlowEntry`
  to `callbackRelay` with `bindReconnect` (TTL-pruned, bounded) and single-use
  `takeReconnect`.
- `internal/handlers/oauth/authcode.go`: `HandleAuthCodeAuthorize` reads
  `reconnectConnectionId`, validates the target row, always server-issues
  `state` and binds it; ordinary login unchanged. `HandleAuthCodeExchange`
  consumes the binding before any upstream call; missing/blank/forged/mismatched
  or replayed state fails closed with 400.
- `web/src/api/endpoints/oauth.ts`: `authcodeAuthorize` accepts optional
  `reconnectConnectionId`.
- `web/src/components/connections/ProviderOAuthModal.svelte`: pass
  `reconnectConnectionId` into `authcodeAuthorize`.

Regression tests cover missing/blank state, forged state, cross-row binding,
replay, client-supplied state ignored, and unusable authorize targets. Existing
reconnect tests updated to drive the authorize-then-exchange flow via
`beginReconnectFlow`.

Verified: `go test -count=1 -race ./internal/handlers/oauth ./internal/db`,
`go vet ./internal/handlers/oauth ./internal/db`, `make vet-svelte`,
`cd web && bun run build`, reconnect E2E, `git diff --check`.
