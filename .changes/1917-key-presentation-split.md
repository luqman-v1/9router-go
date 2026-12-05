### refactor(web): move the API-key presentation helpers into their own module

`web/src/components/keys/ApiKeysTable.svelte` held two unrelated kinds of code:
thirteen pieces of rune state driving reveal timers, batch selection and the
metric pill filters — and nine pure functions that take an `APIKey` and return a
string, a boolean, or a badge list.

Nine functions moved to `web/src/components/keys/keyPresentation.ts`:

| Function | What it answers |
|---|---|
| `secretOf`, `isRevealable` | Is there a plaintext behind this row? |
| `keyLabel` | What the row is called in a list |
| `maskSecret` | The length-preserving mask |
| `dateValue`, `isActive`, `isExpired` | Is this key live, old, or stale |
| `compactTokens` | A budget read as a scale (`12.3k`, `1.5B`) |
| `policyBadges` | The rate/spend/context summary cell |

The two blocks that read rune state stayed: `renderedKey` (reads `shownKeyIds`),
`toggleShow`, `toggleExpanded`, `copy`, and the batch handlers. `cycle` and the
`PillPhase` type also stayed — they exist to drive the four pill runes, and a
helper that cannot be used without its state is not a helper.

Before the move: 456 script lines, 13 runes, 23 functions, of which 9 were pure.
After: 359 script lines, 13 runes, 14 functions, none pure. The file is 1115 →
1019 LOC, and what remains in the script is entirely behaviour.

### The move is mechanical, verified by symbol parity

Every function body is byte-identical to its previous text, comments included —
the mask's length-oracle note, the reasons the badges carry the spent side, and
the `#365` note all travelled with their code. `maskSecret` keeps `•` as its mask
character and its exact-length property, which is the contract the page's
readability depends on.

Parity check across the three sets: 23 original functions = 14 in the component
+ 9 in the module, nothing missing, nothing defined twice.

One import was dropped after the move: `isExpired` is used only *inside*
`policyBadges`, so with `policyBadges` gone the component no longer references
it. `svelte-check` caught it as `'isExpired' is declared but its value is never
read` — the ratchet failed at 1 error against a baseline of 0 and the import was
removed rather than the baseline raised.

### Verification

```
bunx tsc -b                                            # exit 0
bun test src                                           # 1159 pass, 0 fail
bun run ratchet:svelte --tsconfig tsconfig.app.json     # 0 unresolved, 0 errors
bun run build                                          # 1929 KB → 400 KB brotli
bunx oxlint --deny-warnings                            # clean
```

The bundle is the same 1929 KB → 400 KB brotli as `main`. These nine functions
are called from the table rows, so a dropped one would show either a smaller
bundle or a `ReferenceError` on render — neither appears.

Refs #1516
