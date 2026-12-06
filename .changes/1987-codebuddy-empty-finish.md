### fix(proxy): an empty finish_reason must not disarm the terminal injector

CodeBuddy answers with `finish_reason: ""` on its per-choice frames. The SSE
relay counted ANY non-null `finish_reason` as terminal, so the empty string
disarmed the safety net that injects a real terminal before `[DONE]` and a
strict OpenAI client ended the turn with a value outside the schema.

Three deltas, all in the relay:

- `sseHasTerminalValue`: a terminal value must be neither `null` nor `""`, so
  the injector fires for CodeBuddy's frames.
- The injected terminal reports `tool_calls` when the stream relayed a
  non-empty `tool_calls` array, `stop` otherwise — a client that dispatches
  tools off `finish_reason` is no longer told `"stop"` after tool deltas.
- `NormalizeEmptyFinishReason` rewrites `"": ""` to `null` on the wire, wired
  into the CodeBuddy lane through the existing patcher chain.

Verification:

```
go test ./internal/proxy/ -run 'TestSSECopy_EmptyFinishReason|TestSSECopy_InjectedTerminal|TestNormalizeEmptyFinishReason'
   # red before the fix (0 injected terminals), green after
go test ./internal/proxy/... -count=1   # all six packages ok
```

Closes #1971
