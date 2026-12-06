### refactor(web): split the tunnel and Tailscale domain out of EndpointView

`web/src/components/EndpointView.svelte` was 2117 LOC and owned the API endpoint
card, the whole Cloudflare Tunnel + Tailscale lifecycle, their settings modal,
the two disable confirmations and the key table trigger.

| File | LOC | Domain |
|---|---:|---|
| `EndpointView.svelte` | 195 | local endpoint row, API access flags, key table trigger |
| `TunnelSection.svelte` | 1910 | tunnel/Tailscale state, status polling, start/stop, settings modal, disable dialogs, security warnings |
| `EndpointUrlRow.svelte` | 56 | the shared label + URL row used by Local, Tunnel and Tailscale |

No markup or handler changed. The parent keeps the access flags
(`requireApiKey`, `requireLogin`, `hasPassword`) and reads them from settings;
the tunnel section reads the tunnel settings and status itself, so a tunnel
failure cannot blank the local endpoint card. The Local row's "Settings" entry
asks the section to open its Global tab through a request counter.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/tunnelStartInProgress.test.ts e2e/apiKeys.test.ts e2e/bulkKeys.test.ts e2e/mobileApiKeys.test.ts  # 19 pass
cd web && bun test src             # 1159 pass
```

Refs #1516
