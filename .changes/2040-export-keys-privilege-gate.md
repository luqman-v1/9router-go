### fix(security): stop GET /api/providers/{id}/export-keys from handing raw provider credentials to engine client API keys

`GET /api/providers/{id}/export-keys` existed to back up or migrate a
provider's accounts, so it returns the raw stored credential (`data.apiKey`,
falling back to `data.accessToken`) of every connection of the named provider.
The route sits under `middleware.RequireDashboardAuth`, and that gate admits an
engine client API key — the credential handed to a client app — while the
sibling `GET /api/keys` masks its secret column for exactly that caller
(`CallerIsDashboardPrivileged`). A caller holding one client key could therefore
read the gateway's provider credentials, including OAuth access tokens, over the
network on any install with login enabled (#2037).

`HandleExportProviderKeys` now consults `middleware.CallerIsDashboardPrivileged`
before the row read and answers **403** to a caller it does not admit. The
decision is to refuse rather than mask, for two reasons: the payload has no
masked form of a provider credential to fall back to (there is no `keyDisplay`
equivalent), so a masked 200 would report every row as key-less and the Export
Keys modal would silently build an empty export file and the provider-share flow
a link with no credential; and a 200 would still disclose which connections
exist for the provider, which is inventory an engine key has no business
reading. Removing the route from the engine-key-admitted group was rejected
because the always-protected list also excludes an install with login disabled,
which is the documented default local install reaching its own dashboard over
loopback and the only way that install can back up its own keys.

Privileged callers are unchanged: a dashboard session, the local CLI token, and
an install with login disabled still receive the raw credentials, so the Export
Keys modal and the provider-share flow keep working.

Tests (row per caller class, each proven against the pre-fix commit):

| Caller | Expected | On base | With fix |
|---|---|---|---|
| engine client API key, `requireLogin` on | 403, no credential in the body | FAIL — 200 returned the raw `apiKey` | PASS |
| dashboard session cookie, `requireLogin` on | 200 with the raw credential | PASS | PASS |
| login-disabled local install, no credentials | 200 with the raw credential | PASS | PASS |

- `go test ./internal/handlers/dashboard/ ./internal/handlers/ ./internal/middleware/` — pass.
- `gofmt -s`, `golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD)
  ./...` (0 issues), and the six `CROSS_TARGETS` with `CGO_ENABLED=0` — pass.
- `TestHandleExportProviderKeys` previously called the handler with no
  credentials and asserted raw keys; under the fix a caller with no credential is
  anonymous (the fixture's `requireLogin` defaults on), so that test now models
  the default local install with login disabled. The contract it changed — an
  anonymous caller receiving raw credentials — is the defect #2037 reproduces,
  so the change is the fix, not an adjustment to match new code.

Refs #2037