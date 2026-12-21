# 2981 — fix(providers): resolve provider aliases in the caps lookup path

Found in a round-2 origin/main audit (c5a0a6ed1); issue #2937.

- `internal/providers/capabilities.go`: /v1/models publishes providers under
  their registry alias (minimax-code as "mmc"), but the provider-override
  step indexed providerCapabilities raw, so "mmc" missed the minimax-code
  table and fell to the *minimax* pattern (format "minimax", 204800) instead
  of the lane's own claude-adaptive/200000 row. providerCapsTable retries the
  lookup with ResolveAlias on miss — the same canonicalization
  providerCapabilityKeys already applies to token limits — and
  GetCapabilitiesForModel, ExplicitToolSupport and the detail limits lookup
  use it.
- `internal/providers/thinking_levels.go`: GetThinkingLevels matches
  provider-qualified pattern rows against the canonical provider too, so the
  duplicated mmc/mmg pattern entries are gone.
- `internal/providers/caps_tables.go`: the 14 hand-registered alias table
  copies (cx, oc, ocz, dx, hc, oad, ark, bpm, sp, hyp, bzl, cu, pa, syn) are
  deleted; the minimax-code-global/minimax-cn shared-table lines and the nan
  id bridge stay (canonical lanes or id bridges, not published aliases).
