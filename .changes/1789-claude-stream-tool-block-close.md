### fix(translator): stop closing a tool_use block twice on the Claude stream

**The terminal re-emitted blocks the finish chunk had already closed.** The
finish chunk emits each `tool_use` with its `input_json_delta` and
`content_block_stop`. `EnsureStreamClosed` then closes a stream whose usage
trailer never arrived — and it emitted the same blocks a second time. That puts
a `content_block_delta` after a `content_block_stop`, which the Anthropic stream
contract forbids; Claude Code answers "The response stream was malformed. The
response above may be incomplete."

Kiro never sends a usage trailer, so every Kiro tool turn closed through that
path and every one of them was malformed.

`StreamState.ToolsFlushed` records that the finish chunk already emitted the
blocks; `EnsureStreamClosed` skips them when it did. A stream that dies before
any `finish_reason` still emits them, exactly once.

Verified: `go test ./internal/translator/ ./internal/proxy/executor/ -count=1`
green, `go vet ./...` clean, `go test -tags=integration -count=1
./internal/integration/...` green, and a Kiro EventStream replay with
reasoning + text + tool_use now closes every content block exactly once before
`message_stop`.
