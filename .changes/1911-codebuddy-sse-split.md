### refactor(executor): split the CodeBuddy SSE-to-JSON converter out of the forward path

`internal/proxy/executor/codebuddy.go` was 602 LOC. Almost all of it builds and
dispatches a CodeBuddy CN request; `sseToOpenAIJSON` alone (166 lines) does the
unrelated job of folding a non-streaming reply out of an SSE body.

| File | LOC | Domain |
|---|---:|---|
| `codebuddy.go` | 437 | The lane: `codebuddySystemPrompt`, `channelMarkers` + regex, `codebuddyRateLimitRegex`, `ForwardCodebuddyCN`, `sanitizeChannelMarkers`, `extractMessageText`, `copyMap`, `isCodebuddyRateLimit`, `transformCodebuddyBody`, `codebuddyHeaders`, `last8`, `codebuddyConversationHeaders`, `stableConversationUUID`, `firstUserText` |
| `codebuddy_sse.go` | 186 | `sseToOpenAIJSON` |

No behavior, marker list, header set, or converted-field change. Declaration
set 16→16; the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

`sseToOpenAIJSON` takes a `[]byte` and returns `([]byte, bool)` — it touches no
state, no request, no writer. That is what makes the move safe: nothing in the
new file can reach the forward path, and the forward path loses only a call.

`git status` after writing: one modified file, one new — no name collision.

Refs #1516
