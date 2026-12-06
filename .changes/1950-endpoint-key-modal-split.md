### refactor(web): split the API-key create dialog out of EndpointView

`web/src/components/EndpointView.svelte` was 2667 LOC and carried the full
create/bulk key flow next to the endpoint and tunnel settings.

| File | LOC | Domain |
|---|---:|---|
| `EndpointView.svelte` | 2130 | endpoint card, tunnel/tailscale status and settings, key table trigger |
| `ApiKeyCreateModal.svelte` | 586 | create/bulk tabs, quota/context parsing, buyer presets, bulk plan/results, download |

No markup or handler changed. The parent keeps only the open flag bindable and
passes `apiKeys`, `onRefresh` and `onStatusRefresh` into the dialog.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/apiKeys.test.ts e2e/bulkKeys.test.ts e2e/mobileApiKeys.test.ts  # 16 pass
```

Refs #1516
