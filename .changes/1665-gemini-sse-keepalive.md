### fix(gemini): emit empty SSE frames for the /v1beta keep-alive
- A Gemini native client (`google.golang.org/genai`) aborted a
  `/v1beta/models/{model}:streamGenerateContent` stream with `invalid stream chunk`
  whenever the gateway kept an idle connection alive: `iterateResponseStream` skips an
  empty SSE frame (`"\n\n"`) but rejects a comment line (`": keep-alive"`), and the
  shared heartbeat writer could only emit the comment form. The native lane had no
  heartbeat at all, so any pause longer than 15s (long thinking, a slow upstream, a
  queued account) killed the turn.
- `internal/proxy/sse.go` gains `NewHeartbeatWriterWithFrame(ctx, w, interval, frame)`;
  a nil/empty frame falls back to `": keep-alive\n\n"`, and `NewHeartbeatWriter`
  delegates with `nil`, so all OpenAI/Claude lanes are byte-for-byte unchanged. The
  tick body is one critical section (write + flush), so a keep-alive can no longer
  split a data frame.
- `internal/handlers/chat/gemini_v1beta.go` starts the empty-frame heartbeat inside
  `geminiStreamWriter.WriteHeader(http.StatusOK)` — after the 200 is committed — and
  closes it on every exit from the streaming branch, so the error paths still answer
  plain JSON with no keep-alive byte.
- Prior art: `router-for-me/CLIProxyAPI` `173baf1de47ec74e9ce2f60b1fa946ce95fb734c`
  (`sdk/api/handlers/gemini/gemini_handlers.go`). **Not `decolua/9router` parity** — no
  merged upstream commit carries this behaviour.
- Verified red-then-green on `bca8ea257`: `TestHeartbeatWriterWithFrame_*` does not
  compile there, and `TestGeminiStreamGenerateContent_KeepAliveIsEmptyFrame` times out
  with only the data frame on the wire; both pass with the fix.
  `go test -count=1 -race ./internal/proxy/...` and
  `go test -count=1 ./internal/handlers/chat/ -run 'TestGemini'` are green.
