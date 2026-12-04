### refactor(chat): split the chat forwarder from the response writers

`internal/handlers/chat/forward.go` was 753 LOC holding the forwarding entry
point and five response writers that share no state:

| File | LOC | Domain |
|---|---:|---|
| `forward.go` | 261 | `forwardRequest`, `handleClaudeUpstreamJSON`, `handleClaudeUpstreamStream` |
| `forward_response.go` | 519 | `handleStreamResponse`, `sseToClaudeJSON`, `handleJSONResponse`, `respondAsResponses`, `extractLeadingJSONObject` |

No behavior, header, or framing change. Declaration set 8→8; the non-blank
line multiset differs only by the ten checked-write fixes below plus the one
extra `package`/`import` header.

### Lint on the moved code

Ten `errcheck` findings the baseline hid, all in the response writers and all
the same class already settled in #1876:

| Site | Fix |
|---|---|
| `defer hw.Close()` | `defer func() { _ = hw.Close() }()` |
| 4× `hw.Write(...)` | `_, _ = hw.Write(...)` |
| 3× `metrics.ResponseBuf.Write(...)` | `_, _ = ...` |
| 2× `w.Write(...)` | `_, _ = w.Write(...)` |

A failed write to a client that already disconnected is not actionable at these
sites — the surrounding code tracks `totalBytesWritten` and the metrics buffer
separately — so discarding the result matches the existing contract rather than
introducing a new one. `chat.go:202` and `chat_system_handlers.go:47` already
use this form in the same package.

Refs #1516
