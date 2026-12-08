### refactor(web): split the preset modal out of JailbreakView

`web/src/components/JailbreakView.svelte` was 891 LOC. The preset modal — write-a-preset form with markdown preview, import-from-files queue, and import-from-URLs with its result log — is one self-contained unit. It writes through the same preset API and reports through the same page status line; the create/edit openers stay with the parent because they also seed the form.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 424 | page load, summary, global excludes, presets + bindings workspaces, per-key editor, tester, bind modal |
| `jailbreak/JailbreakPresetModal.svelte` | 530 | preset modal: write/files/source tabs, save, file queue upload, URL import, import log |

The modal's open state, editing id, form, error, tab, and preview flag stay bindable props the parent's openers already set; the import state and its handlers move with the modal. The status line remains the parent's string, passed read-only and written through a callback, so the summary strip and both import tabs keep showing the same message. The markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
cd web && bun test e2e/personaKeyScope.test.ts e2e/personaTester.test.ts  # 6 pass
go test ./...                      # full suite
```

Refs #1516
