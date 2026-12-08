### refactor(web): split the Kiro connect panel out of ProviderOAuthModal

`web/src/components/connections/ProviderOAuthModal.svelte` was 1609 LOC. The Kiro lane — method picker (Builder ID, IDC, API key, import token, CLIProxyAPI JSON, Google/GitHub social) and its five sub-forms — is one self-contained lane with its own fields and submit handlers.

| File | LOC | Domain |
|---|---:|---|
| `ProviderOAuthModal.svelte` | 1367 | OAuth dispatch, PKCE/auth-code/device flows, special providers, manual callback |
| `connections/oauth/KiroConnectPanel.svelte` | 307 | Kiro method picker and sub-forms |

The panel owns its eleven fields and submits; the parent keeps `kiroMethod` (bindable), the device-flow opener and the shared poll loop. Error/connecting/close effects go through callbacks the parent already had, and dismissing the modal still clears the social verifier via a reset signal. The markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1161 pass
```

Refs #1516
