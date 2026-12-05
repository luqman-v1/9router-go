### refactor(web): drop the duplicate connection-label helper

`getConnectionLabel` existed twice — once exported from
`web/src/components/quota/connections.ts`, once as a local function in
`QuotaTrackerView.svelte`. The two bodies were the same expression:

```ts
connection.name?.trim() || connection.email?.trim() || connection.displayName?.trim() || null
```

The component now imports the shared one through the existing
`./quota/types` barrel, and its local copy is gone. Both call sites are
unchanged.

### The two were proven equal before one was deleted

Ten cases were run through both implementations and compared: empty object,
each field alone, a padded value, whitespace-only `name` falling through to
`email`, all three fields set, and an all-null row. All ten agreed. The probe
was a throwaway file, removed before the commit; its purpose was to catch a
divergence reading the two expressions side by side would miss, not to add a
test of a helper this commit then deletes.

### Verification

```
bunx tsc -b                                            # exit 0
bun test src                                           # 1159 pass, 0 fail
bun run ratchet:svelte --tsconfig tsconfig.app.json     # 0 unresolved, 0 errors
bun run build                                          # 1929 KB → 400 KB brotli
bunx oxlint --deny-warnings                            # clean
```

Live UI check (§6.H): the helper renders the secondary line of every connection
row on the quota page, so it was exercised against a real binary —

```
bun test e2e/kiroQuotaTracker.test.ts e2e/antigravityQuotaCard.test.ts \
         e2e/connectionIgnoreRateLimit.test.ts          # 6 pass, 0 fail
```

Refs #1516
