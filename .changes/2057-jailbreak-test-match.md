### refactor(web): split the test-match modal out of JailbreakView

`web/src/components/JailbreakView.svelte` was 1913 LOC. The test-match modal — type a model id, see which preset wins and why, then expand the outbound payload preview — is one self-contained lane: all of its state (`testMatchId`, result, error, preview) is local, and the only thing the parent owns is whether the modal is open.

| File | LOC | Domain |
|---|---:|---|
| `JailbreakView.svelte` | 1754 | presets workspace, bindings workspace, per-key editor, tester, auto-sync, preset modal |
| `jailbreak/JailbreakTestMatch.svelte` | 181 | test-match verdict + payload preview |

The parent keeps `testMatchOpen` as a bindable prop because the Presets header button opens the modal; everything else moved with the component, calling the same `api.explainJailbreak` / `api.previewJailbreak` endpoints. The markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
go test ./... -count=1 -timeout 1800s   # green (one unrelated tunnel flake passed on rerun)
```

Refs #1516
