## Quota tracker: render offline quota snapshot for off-connection cards

Fixed an off-connection card rendering from empty `quotaData` instead of the cached `quotaCache.quotaEntry.quotas`. The card now shows cached quota rows (`5h`, `daily`) plus the "Off · last checked" age text without triggering `GET /api/usage/{id}` for the inactive connection.

E2E coverage added: `web/e2e/offlineQuotaCache.test.ts` seeds `localStorage.quotaCacheData`, creates a claude-oauth connection, toggles it off (`PUT /api/connections/{id}` with `isActive: false`), intercepts `**/api/usage/{id}`, and asserts cached quota rows + reset-time text render with `offUsageHits === 0`.

Files:
- `web/src/components/QuotaTrackerView.svelte` — off-branch card reads from `offlineQuota.quotaEntry.quotas`
- `web/src/components/quota/connections.ts` — `isStale` semantics + `quotaCache` mount hydration/write sync
- `web/e2e/offlineQuotaCache.test.ts` — E2E test
