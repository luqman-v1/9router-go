### refactor(web): split the layout editor out of ProfileSettingsView

`web/src/components/ProfileSettingsView.svelte` was 2265 LOC and carried the
Sidebar visibility/order editor and the Usage dashboard panel arrangement next
to the general, security, routing and branding cards.

| File | LOC | Domain |
|---|---:|---|
| `ProfileSettingsView.svelte` | 1838 | general, security/SSO, routing, storage, branding, display, currency |
| `profile/ProfileLayoutEditor.svelte` | 433 | Sidebar visibility/order plus the Usage dashboard panel arrangement |

The parent keeps `hiddenNav` and `navOrder` because the global Save publishes
them as `navVisibility`; the child receives them as bindable props and raises
the existing unsaved reminder through an `onDirty` callback. Drag-and-drop,
presets, arrows and the panel toggles write the same draft as before, and the
two cards stay direct children of the settings grid.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/sidebarVisibility.test.ts e2e/mobileDropdowns.test.ts e2e/unifiedControls.test.ts  # 19 pass
cd web && bun test src             # 1159 pass
```

The two cards were also checked in Chromium: both are direct grid children,
and changing the Usage preset raises the "Unsaved changes" reminder.

Refs #1516
