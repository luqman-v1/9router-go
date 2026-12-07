### refactor(web): split the Cloudflare tunnel tab out of TunnelSection

`web/src/components/TunnelSection.svelte` was 1910 LOC. The Cloudflare settings
tab — status, connection method, quick/named/auto configuration and the origin
repair — is one self-contained lane with its own fields and actions.

| File | LOC | Domain |
|---|---:|---|
| `TunnelSection.svelte` | 1370 | endpoint rows, expose modal shell, Tailscale and global tabs, actions |
| `tunnel/TunnelCloudflareTab.svelte` | 602 | Cloudflare status, method picker, quick/named/auto fields, worker URL, origin repair |

Nine fields stay in the parent as bindable props because the modal footer and
`doStartTunnel` read them; the worker-URL and origin-repair state moved with
the tab because only it touches them. The markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1159 pass
```

Refs #1516
