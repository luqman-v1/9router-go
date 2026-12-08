### refactor(web): split the tool-output compression lane out of TokenSaverView

`web/src/components/TokenSaverView.svelte` was 1344 LOC. The RTK tool-output compression lane — enable toggle, simple/advance tabs, intensity and limits, deduplication, per-category and per-filter granular controls, raw-retention selector, and the live test bench — is one self-contained lane. It syncs from the same `settings` prop the parent passes and writes through the same `patchSetting` path; the filters list and the test-bench samples are its own.

| File | LOC | Domain |
|---|---:|---|
| `TokenSaverView.svelte` | 750 | page load, recommended preset, headroom, caveman, dedup/compact/safe-cleanup toggles, ponytail/adhd, system prompt, cache |
| `token-saver/TokenSaverRtk.svelte` | 639 | tool-output compression: modes, intensity, category/filter controls, retention, test bench |

The recommended-preset action stays in the parent and already patches `rtkEnabled: true`; the child picks that up through its settings sync, exactly as the caveman lane did in #2063. The toggle markup and handler bodies are byte-identical; the only other change is dropping the parent's now-unused clipboard import and the local `rtkEnabled = true` assignment the patch already performs.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
cd web && bun test e2e/tokenSaverWiring.test.ts e2e/tokenSaverDedup.test.ts e2e/tokenSaverSafeCleanup.test.ts  # 4 pass
go test ./...                      # full suite
```

Refs #1516
