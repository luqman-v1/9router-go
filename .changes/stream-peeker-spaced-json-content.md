### fix(proxy): parse JSON SSE frames in HasSSEContent so spaced JSON tool calls and content commit

- Add `hasSSEContentJSON` using `encoding/json/v2` and `handlerutil.UpstreamBody` at the top of `hasSSEContentLine` so SSE chunks serialized with JSON whitespace (`": "`, `", "`) or `input_json_delta` frames are classified accurately, while retaining existing substring checks as fallback for partial or non-JSON lines.
- Add `stream_peeker_json_test.go` covering spaced JSON OpenAI `tool_calls` (with `null` and empty string `content`), text, `reasoning_content`, Anthropic `tool_use` / `text_delta` / `input_json_delta`, and spaced empty turns.
