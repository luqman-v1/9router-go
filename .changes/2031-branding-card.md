### refactor(web): split the white-label branding card out of ProfileSettingsView

`web/src/components/ProfileSettingsView.svelte` still carried the White-label
branding card — application name, logo URL and upload, description, tagline,
login logo, tray name and icon — next to the other settings cards.

| File | LOC | Domain |
|---|---:|---|
| `ProfileSettingsView.svelte` | 1482 | runtime storage, security, routing, SSO, observability, display |
| `profile/BrandingCard.svelte` | 141 | white-label fields, logo upload and its error state |

The seven branding fields stay in the parent because the global Save publishes
them; the child receives them as bindable props, the same shape
`RoutingStrategyCard` and `SsoCard` use. The logo-upload state and its two
functions moved with the card because only they touch it: the upload writes
`appLogoUrl` on the server, adopts the URL from the response, and refreshes
through `onRefresh`.

Markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1159 pass
```

Refs #1516
