### fix(claude): neutralize the OpenCode env-block heading on the Anthropic lane

- Rewrites the OpenCode environment-block heading in Claude Messages `system` prompts (string or block array) before forwarding, avoiding Anthropic's 400 "Third-party apps now draw from your extra usage" billing refusal on Claude connections used by OpenCode (#3079).
- The rewrite only touches bodies containing the exact OpenCode heading; parse/marshal failures forward the original body unchanged.
- Covered by `TestNeutralizeClaudeOpenCodeEnvBlock` (string and block-array system prompts, untouched bodies, invalid JSON).
