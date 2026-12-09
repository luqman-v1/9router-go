### refactor(web): split the model-bindings workspace out of JailbreakView

`web/src/components/JailbreakView.svelte` was 1262 LOC. The model-bindings workspace — provider-prefix and text filters, pagination, multi-select with batch enable/disable/rebind/unbind, per-row edit/toggle/unbind — is one self-contained lane. It reads the armed bindings and the preset library the parent loads; everything else (filters, paging, selection, batch status) is its own.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 889 | page load, summary, global excludes, presets, per-key editor, tester, preset modal, bind modal |
| `jailbreak/JailbreakBindings.svelte` | 415 | bindings list: filters/pagination, selection, batch actions, row actions |

The bind modal stays with the parent because it owns the bind request; the workspace calls back into its openers. One flag crosses the other way: the child mirrors its batch-busy state to the parent so the modal keeps disabling its save button during a batch, exactly as before. The markup is byte-identical apart from the two rewired callbacks and the busy mirror at the existing assignment points.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
cd web && bun test e2e/personaKeyScope.test.ts e2e/personaTester.test.ts e2e/modalBackdropClose.test.ts  # 9 pass
go test ./...                      # full suite
```

Refs #1516
