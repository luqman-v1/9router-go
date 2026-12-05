### refactor(web): split the CLI Tools API types out of the shared type module

`web/src/api/types.ts` was 1440 LOC and is re-exported wholesale by
`client.ts` (`export type * from './types'`). It now splits at the annotated
section boundary the file already carried:

| File | LOC | Domain |
|---|---:|---|
| `web/src/api/types.ts` | 656 | Core shapes: `DatabaseStats`, `ProviderConnection`, `Combo`, `SmartRule*`, `ModelCaps`, `ModelInventory*`, `APIKey*`, `Plan*`, `Guardrail*`, `ProviderStrategyConfig`, `ProviderOverridesResponse`, `TunnelStatusResponse`, `ProviderNode`, and the Hermes per-profile block |
| `web/src/api/types_cli.ts` | 785 | `CliToolSettingsResponse` onward — the CLI Tools configuration surface (Claude Code, Codex, OpenCode, Droid, Crush, Kilo, Cline, Pi, OMP, Hermes profile rows, featured skills) |

### The re-export chain is preserved deliberately

`client.ts` keeps its single line unchanged. `types.ts` ends with

```ts
export type * from './types_cli'
```

so `import type { CliToolSettingsResponse } from '../api/client'` still
resolves — 36 modules import through that path. Splitting without this line
would break every CLI-tools consumer at the type level, and `tsc` would report
it only in the files that name a moved type.

### Verification (the full web gate, not just a build)

```
bun test src                                     # 1159 pass, 0 fail
bun run build                                    # ok, 1929 KB → 400 KB brotli
bun run ratchet:svelte --tsconfig tsconfig.app.json  # 0 unresolved, 0 errors
bunx tsc -b                                      # exit 0
bunx oxlint --deny-warnings                      # clean
```

`bun test` also confirms the export count is unchanged: the moved block
contributes exactly the same exported names, now via the re-export line.

Refs #1516
