### Added

- **`qoder-team` ("Qoder Teams", alias `qdteam`) provider** — a third, strictly isolated Qoder deployment alongside `qoder` and `qoder-cn` (AGENTS.md §3), ported from `magpie-community/plugins` `main` `3feae3425` (qoder 0.2.77). Sign-in on `https://qoder.com.cn/device/selectAccounts`, openapi host `https://openapi.qoder.com.cn`, gateway `https://gateway.qoder.com.cn`. Never aliased onto `qoder` or `qoder-cn`.
- **Organization identity on Teams logins** — device and PAT validation extract `orgId`/`orgName` (top-level `organization_id`/`organizationId`/`orgId` and nested `organization.{id,name}`) into `providerSpecificData`; when present, the connection's email is suffixed `email (Org)` and its name `Name · Org`, so a user's Teams account never collides with their personal `qoder-cn` row.
- **Dashboard, chat and check-in coverage** — connection probe, quota usage (`openapi.qoder.com.cn/api/v2/quota/usage`), COSY-signed model catalog, live `/v1/models` catalog, expired-credential filtering, and the daily check-in campaign list all handle `qoder-team`.
- **Dashboard UI** — Qoder Teams provider page with the `Fetch Qoder Models` button; the tile reuses `qoder-cn.png` artwork (no new binary); quota normalization handles the Teams provider.

### Verification

- `go test ./internal/providers/... ./internal/proxy/executor/... ./internal/handlers/oauth/... ./internal/handlers/dashboard/... ./internal/handlers/chat/... ./internal/qodercheckin/...` and `go vet ./...` pass.
- `bun test src scripts` (1107 pass), `bun run build`, `oxlint --deny-warnings`, and the svelte-check ratchet (0 errors) pass.
- New e2e `web/e2e/qoderTeamProvider.test.ts` fails on base (no catalog entry) and passes with the change; full `bun test e2e/` 127 pass. Before/after screenshots on branch `mriazh/9router-go:pr1595-evidence` — https://github.com/luqman-v1/9router-go/pull/1595#issuecomment-7245733764