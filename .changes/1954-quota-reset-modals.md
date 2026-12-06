### refactor(web): split the reset-credit dialogs out of QuotaTrackerView

`web/src/components/QuotaTrackerView.svelte` was 2115 LOC and carried the Codex
and GLM reset-credit flows next to the quota table, filters and timers.

| File | LOC | Domain |
|---|---:|---|
| `QuotaTrackerView.svelte` | 1656 | quota table, filters, pagination, auto-refresh, row actions |
| `QuotaResetModals.svelte` | 512 | Codex reset-credit list/confirm/redeem and the GLM reset-card equivalent |

No quota, cache or redemption logic changed. The parent asks for a dialog
through a `{kind, conn, n}` request; the dialog calls back into
`refreshProvider` after a redeem. The two `*Consuming` flags are bindable so the
row buttons stay disabled while a redemption is in flight.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/antigravityQuotaCard.test.ts e2e/autoPingSchedule.test.ts e2e/codexPlanOrder.test.ts e2e/kiroQuotaTracker.test.ts e2e/antigravityPlanBadge.test.ts  # 18 pass
cd web && bun test src             # 1159 pass
```

Refs #1516
