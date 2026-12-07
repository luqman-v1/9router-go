### refactor(web): split the quota tracker controls out of QuotaTrackerView

`web/src/components/QuotaTrackerView.svelte` was 1661 LOC. The header controls — provider filter dropdown, account-status filter, Codex quota sort, and the actions menu (email masking, expiring-first, bulk toggles, auto-refresh, refresh-all) — are one presentational lane. The filter state they edit stays in the parent because grouping, empty states and the fetch cycle read it; only the dropdown's own state moved.

| File | LOC | Domain |
|---|---:|---|
| `QuotaTrackerView.svelte` | 1450 | fetch cycle, grouping, empty states, connection cards, modals |
| `quota/QuotaTrackerControls.svelte` | 301 | provider dropdown, status/sort selects, actions menu, expiring-first notice |

Five filter fields are bindable props; bulk/refresh actions arrive as callbacks the parent already had. The dropdown's placement effect and its outside-click / resize / scroll listeners moved with it verbatim, and its selector still closes the menu exactly as before. The markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
bun test e2e/antigravityQuotaCard.test.ts e2e/kiroQuotaTracker.test.ts   # 4 pass
```

Refs #1516
