### refactor(web): split the presets workspace out of JailbreakView

`web/src/components/JailbreakView.svelte` was 1579 LOC. The presets workspace — filter/sort/search, pagination, multi-select with batch export/delete, per-row edit/duplicate/delete — is one self-contained lane. It reads the preset library and usage counters the parent loads; everything else (selection, paging, sorting, batch status) is its own.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 1262 | page load, summary, global excludes, bindings, per-key editor, tester, preset modal, test-match |
| `jailbreak/JailbreakPresets.svelte` | 369 | preset list: filter/sort/pagination, selection, batch actions, row actions |

Create/edit stay with the parent because they drive the preset modal; the workspace calls back into them. Refresh and error reporting go through the callbacks the parent already had (`load`, `importStatus`). The markup is byte-identical apart from the three rewired callbacks.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
```

Refs #1516
