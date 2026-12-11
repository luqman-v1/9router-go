### feat(web): let the operator order the provider sections on Quota Tracker

The Quota Tracker drew every provider in whatever order the connection list
arrived in, so the provider an operator watches all day could sit below six
others they never open. Each section header now carries a drag handle and a
pair of arrow buttons, and the arrangement survives a reload.

| File | What changed |
|---|---|
| `web/src/components/quota/connections.ts` | `orderProviderGroups()` applies a saved order, drops ids this build no longer renders, and appends providers the order does not name |
| `web/src/components/quota/types.ts` | `PROVIDER_ORDER_STORAGE_KEY` beside the other per-browser quota keys |
| `web/src/components/quota/connections.test.ts` | 5 cases: arrange, empty order, removed provider, new provider, inner order preserved |
| `web/src/components/QuotaTrackerView.svelte` | order state, drag handlers, arrow buttons |

The order is a per-browser reading preference, not gateway policy, so it lives
in `localStorage` beside `quotaAutoRefresh` rather than in `settings` — a second
machine keeps its own arrangement and nothing has to be validated server-side.

Two properties the render depends on, both covered by the tests above:

- **A saved id that no longer exists is ignored**, not rendered as an empty
  section. A provider removed from the catalog leaves a stale entry behind.
- **A provider missing from the saved order lands after the arranged ones.** A
  provider added after the operator arranged the list must not be frozen out of
  view or jump to the top.

The header is now the drag target and a separate button is the collapse toggle;
the old single button could not be both. Arrow buttons carry
`aria-label="Move <provider> up|down"`, disable at the ends, and are the keyboard
path, since a drag is mouse-only. They reveal on hover or `:focus-within`.

Verification:
```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun test src/components/quota   # 45 pass
cd web && bunx oxlint --deny-warnings     # clean
cd web && bun run build                   # ok, 1943 KB → 402 KB brotli
```

Checked in a real browser against a running gateway: a move-down click stores
`["codex","antigravity",…]` and the sections swap; a drag of the last section
onto the first stores `["ollama","codex",…]`; a reload keeps both; a saved
order naming a deleted provider renders the rest and skips the dead id; no
console errors.
