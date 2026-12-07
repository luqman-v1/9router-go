### refactor(web): split the Caveman output saver out of TokenSaverView

`web/src/components/TokenSaverView.svelte` was 1785 LOC. The Caveman stage — terse-style output compression, its language/level pickers, live prompt preview and compressor bench — is one self-contained lane: it synced seven fields from `settings`, patched them back, and touched no other stage's state.

| File | LOC | Domain |
|---|---:|---|
| `TokenSaverView.svelte` | 1344 | guide, RTK, dedup/compact/cleanup, headroom, Ponytail, ADHD, custom prompt, caching |
| `token-saver/TokenSaverCaveman.svelte` | 473 | Caveman enable/level/language, sub-tabs, prompt preview, compressor bench |

The child receives the same `settings`/`onRefresh` props the parent already had, so its sync and `patchSetting` are the parent's own logic moved verbatim; the markup is byte-identical. The recommended-preset button stays in the parent and still patches `cavemanEnabled`/`cavemanLevel` — the child's settings sync picks the values up on refresh, exactly as the other stages do.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
```

Refs #1516
