### fix(commandcode): relay large valid SSE frames instead of truncating the answer

- `handleCommandcodeStream` capped an upstream NDJSON line at 256 KiB
  (`scanner.Buffer(make([]byte, 256*1024), 256*1024)`), while the shared SSE
  policy every other provider streams through (`proxy.scanEvents`) accepts
  lines up to 10 MiB. A CommandCode `text-delta` frame larger than 256 KiB —
  ordinary long-form content, a pasted file, a large tool argument — made the
  scanner return `bufio.Scanner: token too long` mid-answer: the client got a
  truncated stream that still ended in `data: [DONE]`, so the truncation was
  invisible, and the non-streaming lane folded the same partial output into a
  `chat.completion`.
- The CommandCode scanner now uses the shared bound (64 KiB initial buffer,
  10 MiB ceiling), matching `internal/proxy/sse_scanner.go`. No new policy: the
  ceiling is the one the gateway already applies to every other SSE path, so a
  frame larger than 10 MiB is still refused rather than buffered without limit,
  and the initial allocation stays at 64 KiB instead of the 256 KiB the old call
  preallocated.
- Verified red/green on `TestHandleCommandcodeStream_FrameSizeBounds` and
  `TestHandleCommandcodeNonStream_LargeValidFrame`: on the base revision the
  large-frame cases fail with `bufio.Scanner: token too long`, and pass with the
  new bound; the over-ceiling case keeps failing on both, which is the bound
  still holding. `gofmt`, `go vet ./internal/proxy/executor/`,
  `go test ./internal/proxy/executor/` and `go test ./internal/proxy/` are green.
- Prior art: CLIProxyAPI (router-for-me) sizes every streaming scanner at 50 MiB
  (`helps.StreamScannerBuffer = 52_428_800`, used by the Kimi, Claude, xAI, Meta
  and Gemini executors) for the same reason — a line limit below the frame size a
  provider legitimately emits cuts a valid answer. This change deliberately keeps
  9router-go's own 10 MiB shared ceiling rather than importing that number.
