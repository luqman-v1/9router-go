### feat(connections): reconnect a selected OAuth row in place

The provider dashboard had no way to renew an OAuth connection's credentials
except deleting the row and signing in again. A relogin that carried a new
token hash minted a *second* row, so the operator's name, priority, enabled
state and `providerSpecificData` stayed on the stale one.

- `POST /api/oauth/authcode/exchange` accepts an optional
  `reconnectConnectionId`. When it is set, the target row is resolved and
  validated (same provider, `authType: oauth`, stored account present) *before*
  any token call, so a missing row, an API-key row or a row of another provider
  fails closed with no upstream request and no write.
- The fresh userinfo email must match the stored account's email
  (case-insensitive). A mismatch is rejected with no mutation — the original
  row is left exactly as it was.
- On success the OAuth-owned fields (`apiKey`, `accessToken`, `refreshToken`,
  `email`, `expiresAt`) are written onto the **selected** row through
  `ReplaceProviderConnectionPayload`, so the row keeps its id, provider, name,
  priority, enabled state and operator settings, and credentials are sealed by
  the existing vault path rather than landing in `data` in the clear.
- The dashboard's per-connection Actions menu gains **Reconnect** for the
  authorization-code flows (`gemini-cli`, `iflow`) on OAuth rows only. It opens
  the same popup sign-in the provider's Connect button uses and carries the
  selected id into the exchange. The id is dropped as soon as the modal closes,
  so an ordinary login afterwards stays ordinary.
- Ordinary sign-in is unchanged: without `reconnectConnectionId` the exchange
  behaves exactly as before.

Upstream prior art: decolua/9router@84b88962266cd41f7fe8dd3bad2b1c7d53662c63
(adds Reconnect to the connection editor and links it to the existing OAuth
flow). The upstream test is JavaScript; the behaviour, not the file, is ported.

Verification:

```
go test -count=1 ./internal/handlers/oauth/          # ok
go test -count=1 ./web/                              # ok
go test -count=1 -run TestAuthCode ./internal/handlers/oauth/   # red without the fix, green with it
go vet ./internal/handlers/oauth/                    # clean
gofmt -s -w internal/handlers/oauth/authcode.go internal/handlers/oauth/authcode_reconnect_test.go
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...   # 0 issues
cd web && bunx oxlint --deny-warnings                # clean
cd web && make vet-svelte                            # 0 unresolved identifiers, 0 errors
cd web && bun test src scripts                       # 1175 pass, 0 fail
```

Not verified here: the AGENTS.md §6.H live-Chromium e2e gate
(`cd web && bun run e2e`) and before/after screenshots, which need a built
gateway binary and a browser session.

Refs #1943