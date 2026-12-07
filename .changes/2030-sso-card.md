### refactor(web): split the SSO card out of ProfileSettingsView

`web/src/components/ProfileSettingsView.svelte` was 1675 LOC. The Single
Sign-On card (OIDC and SAML 2.0 fields) is a self-contained input group: eight
scalars the global Save publishes, and no calls into the parent.

| File | LOC | Domain |
|---|---:|---|
| `ProfileSettingsView.svelte` | 1581 | runtime storage, security, routing, observability, branding, display |
| `profile/SsoCard.svelte` | 131 | auth mode, OIDC issuer/client/secret/scopes, SAML entry point/issuer/certificate |

The parent keeps the eight fields because loading and the global Save publish
them; the child receives them as bindable props, the same shape
`RoutingStrategyCard` uses with no `onDirty` callback, because SSO inputs never
call `markUnsaved()` in the original either.

Markup is byte-identical.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1159 pass
```

Refs #1516
