### fix(proxy): the /v1/responses keep-alive is a real response.in_progress event

Every streaming lane built its `HeartbeatWriter` with `NewHeartbeatWriter`,
whose frame is the `": keep-alive\n\n"` SSE comment — readable by Chat
Completions and Claude Messages clients, but a Responses client parses SSE
events only and has no reader for a comment line. The Vercel AI SDK
(`@ai-sdk/openai`) requires `response.id` (string), `response.created_at`
(number) and `response.model` (string) on a `response.in_progress` event
and aborts the whole stream otherwise, so the first idle tick killed an
otherwise healthy turn mid-flight. `NewHeartbeatWriter` now picks the frame
from the client wire format carried on the context:

- the Responses lane — the bridge lanes and the native passthrough lane
  alike — emits a complete `response.in_progress` event that reuses the
  real response's identity once a whole identity-carrying `data:` line
  (`response.created` / `response.in_progress`) has been written
  downstream, and a per-stream synthetic identity (`resp_keepalive_<ns>`)
  before that, so a keep-alive that lands first still decodes;
- the identity is read only from whole `data:` lines — a frame split across
  writes is buffered, never spliced or half-read — and the pending-line
  buffer is bounded;
- the Gemini native lane keeps its empty `"\n\n"` frame, which
  `google.golang.org/genai` requires, and every other lane keeps the
  `": keep-alive"` comment byte-for-byte.

Verification:

```
go test -race ./internal/proxy/ -count=1                                  # ok
go test ./internal/proxy/executor/ ./internal/handlers/chat/ ./internal/translator/  # ok
gofmt -s -w internal/proxy/sse.go internal/proxy/sse_responses_keepalive*.go
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...  # 0 issues
```

Reverting the frame selection in place (forcing
`newHeartbeatWriter(ctx, w, interval, nil, nil)`) fails all three new
tests with `keep-alive is not an SSE event: ": keep-alive\n\n..."`; the
non-Responses control test passes before and after.

Prior art (secondary, not decolua parity): OmniRoute `main`
`332e93b95be914b8258ff96f3514ee60b7788c4e`,
`open-sse/utils/responsesKeepaliveFrame.ts` and
`open-sse/utils/sseHeartbeat.ts`.