### refactor(web): split the Headroom domain out of TokenSaverView

`web/src/components/TokenSaverView.svelte` was 2484 LOC and carried the
Headroom setup card, its modal, extras install log and status polling next to
RTK, Caveman, Ponytail/ADHD, system prompt and cache cards.

| File | LOC | Domain |
|---|---:|---|
| `TokenSaverView.svelte` | 1785 | RTK, Caveman, Ponytail/ADHD, system prompt, caches, recommended guide |
| `token-saver/TokenSaverHeadroom.svelte` | 734 | Headroom card, setup modal, engine/URL/timeout, extras and log polling |

`headroomEnabled` and `headroomAutostart` stay in the parent as bindable props
because the recommended preset writes them; everything else (engine, URL,
timeout, code-aware/kompress, status, extras) is owned by the child and synced
from the `settings` prop it receives. `patchSetting` is passed through, so
every write still refreshes the same settings object and no API call changed.

Verification:

```
cd web && bun run ratchet:svelte   # 0 unresolved identifiers, 0 errors
cd web && bun run lint             # clean
cd web && bun run build            # ok
cd web && bun test e2e/tokenSaverDedup.test.ts e2e/tokenSaverSafeCleanup.test.ts e2e/tokenSaverWiring.test.ts  # 4 pass
cd web && bun test src             # 1159 pass
```

The card, setup modal and both engine buttons were also driven in a real
Chromium session against the rebuilt binary before the temporary check was
removed.

Refs #1516
