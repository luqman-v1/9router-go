### fix(opencode): alias caller tool names on the free lane so any client passes the gate

- Declared caller tool names deterministically answer 429
  FreeUsageLimitError at the free-tier gate for specific combinations
  (measured live 2026-12-21 against muse-ember-1.1-free: ReportFindings +
  ScheduleWakeup and ReportFindings + DeferredToolPlaceholder refuse every
  time while each tool alone passes, Read/Edit with a `{file_path}` schema
  refuse, and renaming either name breaks the refusal; a cosmetic `cc_`
  prefix does not help). This locked every non-OpenCode client (Claude Code,
  OpenAI/Responses clients, other agent harnesses) out of the free models
  while the official CLI worked from the same machine and egress.
- `ConcealOpenCodeV2FingerprintTools` now aliases every caller declaration
  to `f1..fN` (new `opencode_v2_alias.go`), aliasing history tool calls and
  a declared forced `tool_choice` the same way, for all three wire shapes.
  Upstream JS already aliases the narrower gated-name case the same way
  (declared names containing "terminal", decolua/9router#5319,
  `open-sse/utils/opencodeFingerprint.js`); this generalizes it to every
  caller name on the v2 lane.
- The returned rename map rides the existing restoring writer, so clients
  keep seeing their own tool names. It also maps genuine built-in spellings
  (`read`, `write`, `shell`, ...) back to a colliding caller tool, with
  `path` renamed to `file_path` for complete Read/Write/Edit calls — the
  model sometimes calls the declared built-in instead of the alias.
- Contract change: caller tools no longer travel under their original names
  (`TestConcealOpenCodeV2KeepsCallerToolsDeclared`,
  `TestConcealOpenCodeV2BuiltinNamedCallerToolIsNotDuplicated` and the
  lane-shape tests updated). The client-visible contract is unchanged
  because the restore map is applied on every response path. Pinned by
  `TestConcealOpenCodeV2AliasesCallerNamePairs` (fails on the old code:
  original names declared verbatim, no alias map), by the full translator
  suite, and live against the gate: pair/all-14/Claude-shaped payloads go
  from 429 on base to 200 after, with Claude Code Read/Write/Bash rounds and
  a generic OpenAI tool call (`weather`) restored to the original name.
- Residual: streamed `input_json_delta` arguments of a genuine-spelling
  call keep the model's own parameter spelling (only complete calls get the
  `path` -> `file_path` rename), and that rename assumes the PascalCase
  Claude-style schemas it was measured on.
