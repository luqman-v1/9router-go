### fix(guardrails): restore masked placeholders in streamed tool-call arguments

- Streamed `choices[].delta.tool_calls[].function.arguments` now joins the outbound tap's scannable slots (lane per field, Responses `item.arguments` too), so reversible-mask placeholders split across argument deltas are restored to the original values before reaching the client (#3169).
- The streamed rewrite now runs per lane, so a frame carrying both `delta.content` and tool-call arguments restores each field into itself instead of merging them; clean frames still relay byte-for-byte.
- Regression tests cover the split-placeholder arguments stream, a foreign session staying masked, and the mixed content+arguments frame. Residual gap unchanged: Anthropic `content_block_start` input object values are not string slots.
