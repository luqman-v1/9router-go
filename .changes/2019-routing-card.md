### refactor(web): split the routing strategy card out of ProfileSettingsView

`web/src/components/ProfileSettingsView.svelte` was 1835 LOC and carried the
Default Routing Strategy card next to the general, security, SSO, observability,
branding and display cards.

| File | LOC | Domain |
|---|---:|---|
| `ProfileSettingsView.svelte` | 1675 | runtime storage, security, SSO, observability, branding, display |
| `profile/RoutingStrategyCard.svelte` | 211 | fallback strategy, sticky limit, combo routing, timeout, check-in toggles |

The parent keeps the ten routing fields because the global Save publishes them;
the child receives them as bindable props and raises the unsaved reminder
through an `onDirty` callback, the same shape `ProfileLayoutEditor` uses. The
Codex tier-order input writes the same normalized list as before and raises the
reminder through the same callback.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test src             # 1159 pass
```

Refs #1516
