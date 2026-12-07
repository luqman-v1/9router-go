### fix(executor): gate the opencode-go Gemini non-stream lane and map finishReason through the house table

`geminiNonStream` (`internal/proxy/executor/gemini.go`) wrote the upstream body
straight to the client with `w.WriteHeader(http.StatusOK)` and no validation at
all, so an unusable 200 was served as a successful empty completion:

| upstream 200 body | before | after |
|---|---|---|
| `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[]}` | 200 `{"choices":[]}` | 502 upstream failure |
| `{"candidates":[]}` | 200 `{"choices":[]}` | 502 upstream failure |
| `{"error":{"code":429,"message":"Quota exceeded",...}}` | 200 `{"choices":[]}` | 502, provider's reason kept |
| empty body | 200, zero bytes | 502 upstream failure |
| `<html>502 Bad Gateway</html>` | 200, HTML relayed as JSON | 502 upstream failure |
| `{"candidates": [` (truncated) | 200, partial JSON relayed | 502 upstream failure |

Because the lane returned `nil` every time, combo fallback never rotated, the
account's strike state was never updated, and the usage ledger recorded the turn
as a served completion. The lane now runs the same gates as `jsonResponse` and
`handleJSONResponse`: `proxy.InbandErrorFailure` for a provider-injected error
envelope, `proxy.EmptyUpstreamError` on the converted OpenAI body, and a 502
`*proxy.UpstreamError` from the shared converter when the body is empty,
unparseable or carries no candidates.

The same function also mapped `finishReason` with a naive `strings.ToLower`, so
the client received finish reasons outside the OpenAI enum — `SAFETY` as
`"safety"`, `MALFORMED_FUNCTION_CALL` as `"malformed_function_call"`,
`RECITATION` as `"recitation"` — while the streaming lane and every other
Gemini lane send `content_filter`. The hand-rolled conversion is gone: the lane
now calls `translator.TranslateGeminiResponseToOpenAI`, the converter the
streaming path, the antigravity handler and `zedGeminiWhole` already use, so
`finishReason` rides `geminiFinishToOpenAI` (`MAX_TOKENS` → `length`;
`SAFETY`/`RECITATION`/`BLOCKLIST`/`PROHIBITED_CONTENT`/`LANGUAGE`/`SPII` and
the image variants → `content_filter`; anything else → `stop`), usage metadata
is reported in full, and a `functionCall` part survives as an OpenAI tool call
with `finish_reason: tool_calls` instead of being relayed as blank text.

Verification:

```
go test -run TestGeminiNonStream ./internal/proxy/executor/ -count=1   # green with the fix
go test -race -count=1 ./internal/proxy/executor/                      # ok, 44s
go test -count=1 ./internal/translator/ ./internal/proxy/              # ok
gofmt -s -l internal/proxy/executor/gemini.go internal/proxy/executor/gemini_nonstream_test.go
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...   # 0 issues
CROSS_TARGETS portability loop (CGO_ENABLED=0, 6 pairs)                 # all build
```

With the fix reverted in place (pre-fix conversion logic kept under the new
signature) both new tests fail: every unusable-body case returned `nil` with a
200 already written — `empty_body` writes a zero-byte 200, `html_error_page`
relays the HTML verbatim — and the finish-reason table reports `safety`,
`recitation`, `malformed_function_call`, `blocklist`, `prohibited_content`,
`language`, `spii`, `unknown_reason` where the house table says
`content_filter`/`stop`.

Pre-existing failures on this host, reproduced on a pristine `origin/main`
worktree and unrelated to this change: `TestDiagnoseHostnameRejectsUnresolvable`
(internal/tunnel — the resolver maps every name into `198.18.0.0/15`),
`TestTargetPrivate_RespectsAllowPrivateNetworking` (internal/handlers/media —
same resolver cause), `TestCheckPortReportsNonHealthAnswerAsForeign`
(cmd/9router-go — a live local gateway daemon holds port 20130).

Refs #2032, #2033