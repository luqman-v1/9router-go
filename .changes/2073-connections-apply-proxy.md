### refactor(web): split the apply-proxy modal out of ProviderConnectionsCard

`web/src/components/connections/ProviderConnectionsCard.svelte` was 1586 LOC. The bulk Apply Proxy modal — pool list with search, one-to-one rotation, unbind-all, and the sequential assignment loop with its cancel flag and progress counter — is one self-contained lane.

| File | LOC | Domain |
|---|---:|---|
| `ProviderConnectionsCard.svelte` | 1415 | toolbar, tabs, connection rows, per-row proxy picker, add actions |
| `connections/ApplyProxyModal.svelte` | 204 | bulk apply: pool search, rotate/unbind, assignment loop, progress |

The modal owns its search, progress and abort state; the parent keeps only the open flag (bindable `show`) and passes the same `proxyAssignmentPayload` helper both lanes already shared. The markup is byte-identical apart from the visibility flag's name.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
```

Refs #1516
