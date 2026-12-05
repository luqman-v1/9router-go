### fix(translator): linear tool-argument buffering

- Replace the O(N^2) `map[int]string` `+=` accumulation in the OpenAI→Claude
  stream translator with a `*strings.Builder` per tool index (CLIProxyAPI
  `codex_claude_response.go` `updateCodexFunctionCallArguments`, main
  `c5e4a6d6`). Each streamed arguments fragment is now an amortized O(1)
  append, and the finish-time flush reads the buffer in O(1).
- Regression covers both the finish chunk and the forced
  `EnsureStreamClosed` flush; benchmark shows 0 allocs/op through the
  builder path.
- Verified: `go test -race ./internal/translator/ -run TestTranslateOpenAIToClaudeStreamToolArgs`,
  `go test -bench BenchmarkToolArgBufferGrowth`, `go vet`, `gofmt`,
  `git diff --check`.
