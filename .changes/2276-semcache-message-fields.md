### fix(semanticcache): include message tool calls and reasoning in the cache key

- The message loop in `BuildCacheKey` now hashes `ReasoningContent`, `ToolCallID`, and `ToolCalls` alongside role and content.
- Tool calls are folded as canonical JSON, matching how tools and `tool_choice` are already keyed.
- Regression coverage pins that differing reasoning, tool calls, or tool-result ids produce different semantic-cache keys.