### refactor(web): split the auto-sync card out of JailbreakView

`web/src/components/JailbreakView.svelte` was 1754 LOC. The auto-sync card — repositories the preset library follows, re-read on boot and every hour — is one self-contained lane: it owns its source list, save/rollback, pass runner and status line, and nothing else on the page reads that state.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 1579 | summary, how-it-works, global excludes, presets, bindings, per-key editor, tester, preset modal |
| `jailbreak/JailbreakAutoSync.svelte` | 184 | source list, follow form, sync pass, status line |

The child loads its sources on mount exactly as the parent's `load()` did, calling the same endpoints; the markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
```

Refs #1516
