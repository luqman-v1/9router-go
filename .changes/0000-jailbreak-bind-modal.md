### refactor(web): split the model-binding dialog out of JailbreakView

`web/src/components/JailbreakView.svelte` was 2415 LOC and carried the
add/edit binding dialog, its preset comboboxes and the bulk-arm picker next to
the preset library and sync card.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 1913 | preset library, binding list, sync card, import, test-match and playground |
| `jailbreak/JailbreakBindModal.svelte` | 569 | add/edit binding, single-id form, bulk-arm catalog picker |

The parent asks for the dialog through a `{kind: id?, cfg?, n}` request and
passes `presets`, the shared `loadModelCatalog` loader, `load` as `onSaved`,
and bindable `bindModelId` so `JailbreakKeyScope` keeps receiving the id being
edited. `busy` preserves the existing disabled state while a batch action
runs. No API call, validation or list behaviour changed.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/personaKeyScope.test.ts e2e/personaTester.test.ts e2e/modalBackdropClose.test.ts e2e/modalEscapeStack.test.ts  # 10 pass
cd web && bun test src             # 1159 pass
```

The bind → edit → bulk flow was also driven in a real Chromium session against
the rebuilt binary before the temporary check was removed.

Refs #1516
