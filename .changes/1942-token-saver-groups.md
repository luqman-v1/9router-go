### Changed

- **Token Saver groups its rows by stage.** The page's flat list of twelve rows now reads under three headings — TOOL OUTPUT (RTK, tool-output dedup, aged-output compaction, deterministic whitespace cleanup), CONTEXT & PROMPT (Headroom, Caveman, Ponytail, I-have-ADHD, custom system prompt, REA allow) and CACHING (exact-match prompt/response cache, semantic cache) — so an operator sees which stage of the request lifecycle each saver acts on, and the duplicated in-card page header is gone.
- **Gateway-native Token Saver features carry attribution.** The four savers added to the gateway itself — Deduplicate repeated tool output, Compact aged tool output, Safe whitespace cleanup and Prompt / Response Cache — link `(lw-xiong)` beside their title, matching how the vendored engines (rtk, headroom, caveman, ponytail, rea) link theirs. Pure template change: no settings key, handler or toggle behaviour moves.

### Verification

- `cd web && bunx svelte-check --threshold error` — 0 errors.
- `cd web && bun test e2e/tokenSaverWiring.test.ts e2e/tokenSaverDedup.test.ts e2e/tokenSaverSafeCleanup.test.ts` — 4 pass, 0 fail (16 expect() calls). `bun test e2e/comboOrderStrategies.test.ts` — 3 pass, 0 fail (full-suite run shows load-timeouts in that file that pass in isolation on this branch and on a pristine base).
- `cd web && bun run build` — real SPA build passes (no Go files changed).
- Before/after screenshots in `docs/pr1942-screenshots/`: flat list before, three stage groups plus the four `(lw-xiong)` links after.
