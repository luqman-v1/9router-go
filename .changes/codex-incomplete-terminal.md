### 🐛 A truncated Responses turn now reaches Chat clients with its real finish reason

- The Responses→Chat converter (`ProcessCodexEvent`) only understood `response.completed`, so a `response.incomplete` terminal was dropped and `writeSSEFinish` closed the turn with a fabricated `finish_reason: "stop"`. A client read an answer cut at the output limit as whole and stopped mid-task.
- `response.incomplete` (and the `response.done` alias) are now terminal: `max_output_tokens` maps to `finish_reason: "length"`, `content_filter` to `"content_filter"`, and a cut tool call keeps `"tool_calls"` so the client still runs the arguments that arrived.
- An incomplete terminal with no reason (or one with no Chat spelling) is reported as `"length"`, never `"stop"`: a truncated turn can no longer be mistaken for a complete one, across consecutive turns of an agent session.
- This closes the Responses→Chat direction of the same truncation contract the Chat→Responses translator already honours (`response.incomplete` for `length`/`content_filter`/truncated tool arguments, #747).
