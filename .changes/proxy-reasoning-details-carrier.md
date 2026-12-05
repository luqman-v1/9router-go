### fix(proxy): count `reasoning_details` as an answer carrier

A stream whose only output is thinking under `delta.reasoning_details` — the
array field gateways modelled on OpenRouter use — was read as an empty turn.
`completionProbe` knew `content`, `tool_calls`, `function_call`,
`reasoning_content`, `reasoning` and `refusal`, but not `reasoning_details`, so
the pre-commit peek refused a healthy stream with 502
`upstream event stream carried no completion chunk` and combo fallback moved on
from a model that had answered. The non-stream checks (`EmptyUpstreamError`,
`IsZeroContentResponse`) shared the same blind spot.

The probe now counts a non-empty `reasoning_details` array (or string) as an
answer, via `probeHasReasoningDetails`, matching what
`reasoningTextFromDeltaMap` already does when aggregating the same alias. An
empty array still reads as no answer.

Verified: `go test ./internal/proxy/ -run
'TestEmptyUpstreamError|TestIsZeroContentResponse|TestPeekFirstStreamEvent'`,
`go test ./internal/proxy/...`, `go test ./internal/handlers/chat/`, and
`go build ./...` all pass. New cases pin the positive (reasoning-only stream is
committed and replayed byte for byte) and the negative (empty array is not an
answer).
