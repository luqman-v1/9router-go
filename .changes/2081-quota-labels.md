### refactor(web): move the quota display-label helpers out of QuotaTrackerView

`QuotaTrackerView.svelte` keeps a view plus the pure helpers that name things: Kiro auth method and region, the secondary account label, auto-ping eligibility, the ambiguous-plan read, and the Codex reset-credit count. They were inline in a 1451-line file although the `quota/` module already holds the rest of the pure helpers behind one barrel.

| File | LOC | Domain |
|---|---:|---|
| `QuotaTrackerView.svelte` | 1401 | state, data loading, timers, per-connection actions |
| `quota/labels.ts` | 62 | connection and usage-response display labels |
| `quota/labels.test.ts` | 102 | pins each helper's behavior |

The functions moved verbatim and the view imports them from the existing `./quota/types` barrel, the same path every other helper uses, so no call site changed shape. The new tests exercise the branches the view already relied on: Kiro region from an explicit field versus a profile ARN, label precedence, non-oauth auto-ping for Command Code, and reset-credit clamping.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1178 pass (1161 existing + 17 new helper tests)
cd web && bun test e2e/antigravityQuotaCard.test.ts e2e/kiroQuotaTracker.test.ts  # 4 pass
go test ./...                      # full suite
```

Refs #1516
