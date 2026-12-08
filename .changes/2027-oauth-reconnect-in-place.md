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
  `email`, `expiresAt`) are merged onto the **selected** row by
  `Repo.MergeReconnectOAuthData`: the row is re-read at write time, the fields
  merge onto the payload as it exists then (an operator edit landing while the
  sign-in popup is open survives, the authorize-time snapshot is gone), and the
  redacted payload plus its sealed columns persist in ONE guarded UPDATE that
  pins provider, authType, the stored account email and the exact data/sealed
  bytes the merge prepared against. A row changed underneath the flow matches
  zero rows and the exchange answers 409 with nothing written. An omitted
  refresh token is preserved. The row keeps its id, name, priority, enabled
  state and operator settings, and the credential never sits plaintext in `data`.
- The dashboard's per-connection Actions menu gains **Reconnect** for the
  authorization-code flows (`gemini-cli`, `iflow`) on OAuth rows only. It opens
  the same popup sign-in the provider's Connect button uses and carries the
  selected id into the exchange. The id is single-use: it rides that one
  exchange and is dropped when the modal closes, so an ordinary login
  afterwards stays ordinary.
- Ordinary sign-in is unchanged: without `reconnectConnectionId` the exchange
  behaves exactly as before.

Upstream prior art: decolua/9router@84b88962266cd41f7fe8dd3bad2b1c7d53662c63
(adds Reconnect to the connection editor and links it to the existing OAuth
flow). The upstream test is JavaScript; the behaviour, not the file, is ported.

Verification:

```
go test -count=1 ./internal/db/ -run TestMergeReconnectOAuthData   # ok
go test -count=1 ./internal/handlers/oauth/          # ok
go test -count=1 -tags integration -run TestPGReconnectMergeGuardedUpdate ./internal/db/   # ok (local PG, via pg-smoke in CI)
go vet ./internal/db/ ./internal/handlers/oauth/     # clean
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...   # 0 issues
cd web && bunx oxlint --deny-warnings                # clean
cd web && make vet-svelte                            # 0 unresolved identifiers, 0 errors
cd web && bun test src scripts                       # 1177 pass, 0 fail
cd web && bun run e2e                                # 173 pass, 0 fail (real binary + Chromium)
```

§6.H evidence: `web/e2e/providerOAuthReconnect.test.ts` drives the built
binary through the real sign-in modal and asserts the exchange carries the
selected id, and that dismissal clears it (an ordinary Connect omits it).
Before/after screenshots at 1440x900 are committed under
`docs/pr2027-screenshots/`.

Refs #1943
