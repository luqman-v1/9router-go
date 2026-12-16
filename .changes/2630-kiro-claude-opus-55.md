### feat(kiro): publish the claude-opus-5.5 family upstream serves

Upstream parity: decolua/9router@5f925cf9.

- The `kiro` and `kr` catalogs publish the four Opus 5.5 ids upstream serves — `claude-opus-5.5`, `claude-opus-5.5-thinking`, `claude-opus-5.5-agentic`, `claude-opus-5.5-thinking-agentic`. Both lanes stopped at `claude-opus-5`, so a Kiro request for any of them was refused as an unknown model and `/v1/models` never listed them.
- Each id resolves to the exact caps row in `internal/providers/caps_tables.go`: 1M context, 128K max output, `claude-adaptive` thinking, and the `thinkingCanDisable:false` / `forcedToolChoice:false` flags ported from upstream `f3e1f716`. The pattern row `*claude*opus-5*` is what keeps them off the generic `*claude*opus*` budget row, which declares no window and would otherwise publish the 128000/4096 floor.
- The dashboard's `kr` block carried only the dashed `claude-opus-5-5` row the gateway does not serve; it now carries the upstream dotted spellings and the three variants, so the dashboard and `/v1/models` agree.
- Verified red on `origin/main` (the four ids absent from both kiro lanes) and green on the branch, plus the full `internal/providers` suite — which includes the dashboard catalog parity gate — and `bun test src/lib/models`.