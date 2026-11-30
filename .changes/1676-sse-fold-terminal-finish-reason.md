### Fixed

- A trailing SSE chunk with an empty, whitespace-only, `null` or absent `finish_reason` no longer erases the terminal reason an earlier chunk reported in the Chat (`sseToClaudeJSON`) and CodeBuddy (`sseToOpenAIJSON`) non-streaming folds; a real `SAFETY` / `MAX_TOKENS` / `tool_calls` reason was previously masked as an empty string or `"stop"`. A nonempty reason still latches and a stream that never reported one still folds to `"stop"` (prior art: CLIProxyAPI `0b29bf1`).
