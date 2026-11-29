### ✨ FEATURE: `GET /v1/me/status` and `GET /v1/me/sessions` self-service reads

- **A key holder can now ask the gateway about itself.** `GET /v1/me/status`
  answers with the authenticated key's identity (`id`, `name`, `isActive`,
  `createdAt`, `expiresAt`, `lastUsedAt`, `usedCount`), every ceiling configured
  on it (`rateLimitRPM/RPH/RPD/TPM`, `rateLimitConcurrency`, `tokenQuota`,
  `limitMicros`, `limitTokens`, `budgetPeriod`, `alertPct`, `hardCutoff`,
  `contextLimit`), its model allowlist, and its spend in four windows: the UTC
  day, the UTC ISO week (Monday 00:00), the UTC month, and lifetime.
- **`GET /v1/me/sessions` pages the same ledger grouped by
  (provider, model, endpoint)** — the finest identity `usageHistory` records,
  since it stores no session id. `from`/`to` are RFC3339 bounds, `sort` is
  `lastSeen|firstSeen|requests|tokens|cost`, `order` is `asc|desc`, `limit` is
  1..100 (default 50) and `offset` is `>= 0`; the response carries `sessions`,
  the pre-pagination `total`, `limit` and `offset`. `model` / `provider` query
  filters are omitted to match `OmniRoute@v3.8.54` `sessionsQuerySchema`
  (`project/client/clientSessionId/from/to/sort/order/limit/offset`).
- **Attribution is the ledger's own three-way match** (`clientKey` masked, plus
  the raw and masked spellings in `apiKey`), the same predicate the token quota
  and the per-period budget already read, so rows the upstream Next.js dashboard
  wrote count for their key and one key never sees another's rows.
- **Both paths are registered twice** (`/me/...` and `/v1/me/...`) because
  `RequestLogger` strips a leading `/v1/` before routing; the explicit form
  keeps the documented path reachable through a router without that middleware.
- **An unauthenticated caller gets 401** — a missing key or the `env-key` with
  an empty id — and an invalid `sessions` query gets 400 naming the parameter,
  rather than a silently different page.
- **Provenance: OmniRoute@v3.8.54**
  (`src/app/api/v1/me/{status,sessions}/route.ts`,
  `src/lib/usage/apiKeySelfService*.ts`). Ported as a contract, not a
  transliteration: OmniRoute's per-key `usage_limit` / `token_limit` /
  `key_quota` rows and its `agentSessions` table have no equivalent here, so the
  windows are computed from `usageHistory` and the groups from the ledger's own
  columns. No new table or column: the statements read `apiKeys`,
  `usageHistory` and `api_key_model_access` as they exist, with `?` placeholders
  and no engine date function, so SQLite and PostgreSQL answer identically.
- Verified: `go test ./internal/db/ ./internal/handlers/ ./internal/handlers/chat/`
  (window aggregation, key isolation, grouping/sorting/pagination, 401/400/200
  handler paths, and a router test pinning all four registered paths) and
  `go vet ./...`.
