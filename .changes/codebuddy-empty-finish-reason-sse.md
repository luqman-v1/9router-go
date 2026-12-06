### Fixed

- Normalize empty CodeBuddy SSE `"finish_reason":""` fields to `null` before downstream stream relaying, and emit `"finish_reason":"tool_calls"` (instead of `"stop"`) when `sseCopier` injects a terminal frame after tool-call deltas (Closes #1971).
