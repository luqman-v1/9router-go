### refactor(chat): split the smart-router sticky session and System One lane from the routing core

`internal/handlers/chat/smart_router.go` was 616 LOC. Three concerns share only
the `smartChoice`/`smartRouteState` types:

| File | LOC | Domain |
|---|---:|---|
| `smart_router.go` | 391 | The routing core: the consts, `smartChoice`, `smartRouteState`, `smartRouteStateKey`, `extractSmartPromptState`, `hasRoleAndNoContent`, `lastSmartMessageContent`, `smartTextOf`, `truncateSmartState`, `buildSmartCriteria`, `parseSmartRouteAnswer`, `orderModelsBySmartChoice`, `containsString`, `smartSwitchThreshold`, `resolveSmartChoice`, `applySmartRouting`, `withSmartRouteState` |
| `smart_router_sticky.go` | 130 | Sticky sessions: `getSmartStickyModel`, `setSmartStickyModel`, `clearSmartStickySession`, `pruneSmartSticky`, `smartStickyKey`, `clearFailedSmartSticky` |
| `smart_router_systemone.go` | 132 | The System One lane: `querySystemOneRouter`, `systemoneTargetURL`, `buildSystemoneURLFromOverride` |

No behavior, threshold, sticky-window, or URL-building change. Declaration set
25→25; the non-blank line multiset is identical apart from the two extra
`package`/`import` headers.

**Sticky state is separated because it is mutable and shared.** The six sticky
functions read and write a handler-owned map guarded by its own lifetime; the
routing core is pure decision-making over a request and a candidate list.
Keeping the two apart means a change to how long a stick lasts is never a diff
inside the function that decides which model to pick.

`git status` after writing: one modified, two new — no name collisions.

Refs #1516
