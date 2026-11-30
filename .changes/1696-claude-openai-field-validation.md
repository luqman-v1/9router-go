### fix(translator): validate Claude max_tokens, top_p and stop_sequences on the OpenAI lane

- `ClaudeRequest.MaxTokens` was `*int`, so a client sending `"max_tokens": "4096"`
  failed the `json.Unmarshal` of the whole Claude body and `TranslateClaudeToOpenAI`
  answered `400 translation error` — no field of that request translated. `0` and
  `-5` passed the decoder and reached the upstream verbatim.
- `ClaudeRequest` had no `top_p` and no `stop_sequences` member and `OpenAIRequest`
  had no matching field, so both valid Claude controls were silently dropped on
  every converted lane (non-Claude targets, and combos through
  `claudeBodyForNonClaudeUpstream`).
- The three members are now held as `jsontext.Value` and validated on conversion:
  `max_tokens` accepts only a whole JSON number above zero (forwarded as
  `max_completion_tokens` for gpt-5/o-series per `requiresMaxCompletionTokens`),
  `top_p` only a finite JSON number (`1e400` is rejected rather than forwarded as
  `+Inf`), and `stop_sequences` a non-empty string or the non-empty string members
  of an array, emitted as OpenAI's `stop`. Anything else is omitted, so one bad
  control no longer costs the request.
- Verified red/green on `TestTranslateClaudeToOpenAI_OptionalFieldValidation`
  (`internal/translator/claude_openai_fields_test.go`, 17 cases): on `3fe21ac04` the
  suite does not compile (`OpenAIRequest has no field TopP/Stop`) and the
  string-encoded `max_tokens` case fails the unmarshal. `gofmt -l`,
  `go vet ./internal/translator/...`, `go test ./internal/translator/...`,
  `./internal/handlers/chat/...`, `./internal/semanticcache/...`,
  `./internal/promptcache/...` and `./internal/proxy/executor/...` are green.
- Prior art: CLIProxyAPI (router-for-me) `36c837c64253b5dacff228921c274fca7c9d6ae7`
  (PR `#8214`) applies the same accept/omit rule to the same three controls in
  `internal/translator/openai/claude/openai_claude_request.go`. This is CLIProxyAPI
  prior art, **not** `decolua/9router` parity; only the contract is ported, the Go
  implementation is typed and native.
