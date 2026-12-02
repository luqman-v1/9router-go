### feat(commandcode): align the data bridge with CLI v1.88.5

Upstream decolua/9router@b114fa9f parity (v0.5.116): the CommandCode request
bridge carries the CLI v1.88.5 fixes for the data-path crashes coding agents
hit when they execute tools.

- A `role:"tool"` turn resolves its `toolName` through the assistant turn's
  `tool_calls` id and falls back to the literal `"unknown"` — the OpenAI SDK
  and Claude Code omit the name, and an empty `toolName` crashes the
  provider's /alpha/generate.
- A failed tool execution (`is_error`, or `status:"error"`) is carried as
  `{type:"error-text"}`, per the CLI wire protocol.
- The dummy `" "` reasoning block is gone: a reasoning block is emitted only
  for non-blank reasoning text.
- Tool arguments are rescued — unparseable → `{raw: s}`, scalar-parseable →
  `{value: parsed}` — instead of being cleared to `{}`; `function.arguments`
  is read first with the top-level `input` (Responses shape) second.
- The envelope gains `memory: null`, `taste: null`, `skills: null` and
  `permissionMode: "standard"`.
- Reasoning effort is read from `reasoning_effort ?? output_config.effort ??
  reasoning.effort` (string only) and clamped to the provider's level set
  (`auto` → `high`, `minimal` → `low`, anything outside the set dropped).

The `max_tokens` fallback stays 1024, not upstream 64000: the free tier the
provider bills against rejects a larger budget (documented divergence).

Three existing assertions were scoped to the old contract and are updated with
the upstream citation (AGENTS.md §5.C.5): the tool-result table's empty
`toolName`, the tool-call turn's `" "` reasoning placeholder, and the
placeholder test itself — now a table pinning kept/dropped/absent reasoning.
Every new contract has a test that fails on base.
