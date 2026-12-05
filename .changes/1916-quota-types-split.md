### refactor(web): split the quota helpers out of the quota type module

`web/src/components/quota/types.ts` was 1054 LOC: constants and interfaces, and
then 800 lines of pure helpers that happened to live in the same file.

| File | LOC | Domain |
|---|---:|---|
| `types.ts` | 92 | Constants + interfaces (`NormalizedQuota`, `QuotaEntry`, `Pagination`, `Totals`, `ProviderConnectionLike`, `ProviderConnectionGroup`, `QuotaVisibility`) plus a barrel re-export |
| `connections.ts` | 218 | Grouping, sorting, pagination, and the localStorage quota cache |
| `format.ts` | 100 | Percentage and reset-time formatting |
| `visibility.ts` | 52 | `filterQuotasByVisibility`, `getHiddenQuotaRows` |
| `parse.ts` | 605 | `parseQuotaData` — the per-provider payload parser |

### The barrel keeps every call site unchanged

`types.ts` ends with `export * from './connections' | './format' | './visibility' | './parse'`, so `QuotaTrackerView.svelte` — the only consumer, importing 30 names through `'./quota/types'` — needs **no edit at all**. A split that forced a 30-name import rewrite would be a much larger diff for the same result.

### Two symbols had to move with their consumer, not stay with the types

The first `tsc -b` after the split failed with four errors, and two were real
placement mistakes rather than typos:

- `codexQuotaOrder` + `CODEX_QUOTA_ORDER` were used only by `parseQuotaData`,
  but landed in `connections.ts` because they sat between two connection
  helpers in the original order. Moved to `parse.ts`.
- `connections.ts` needed `Totals` and `QUOTA_CACHE_KEY`, which live in
  `types.ts` — added to its import instead of duplicating them.

Both were caught by `tsc -b`, which is why that check runs before the build.

### Verification — the full web gate

```
bunx tsc -b                                          # exit 0
bun test src                                         # 1159 pass, 0 fail
bun run ratchet:svelte --tsconfig tsconfig.app.json   # 0 unresolved, 0 errors
bun run build                                        # 1929 KB → 400 KB brotli
bunx oxlint --deny-warnings                          # clean
```

The bundle size is **identical** to `main` (1929 KB → 400 KB brotli), which is
the strongest available evidence that no code was dropped and no module fell
out of the graph.

Refs #1516
