### refactor(executor): split the OpenAI request normalisers from the forward and stream path

`internal/proxy/executor/openai.go` was 850 LOC holding two things: the
request-body rewrites that make a client body acceptable to a specific upstream,
and the forwarding/streaming path that moves bytes.

| File | LOC | Domain |
|---|---:|---|
| `openai.go` | 634 | Transport: `sseSniffBytes`, `sniffStreamHead`, `firstLineStart`, `replayBody`, `applyToolNameAlias`, `ForwardOpenAI`, `execSSEStream`, `isEventStreamResponse`, `sseStreamOpts`, `sseStream`, `captureUsageFromSSEChunk`, `jsonResponse`, `sseDataFrames` |
| `openai_normalize.go` | 222 | Body normalisation: `renameMaxTokensBody`, `volcengineArkGLM5OutputCeiling`, `volcengineArkKimiOutputCeiling`, `clampVolcengineArkOutputTokens`, `volcengineArkOutputCeilingFor`, `DowngradeJsonSchemaToJSONObject`, `normalizeGroqGPTOSSRequest`, `clampGroqReasoningEffort`, `isGroqGPTOSSModel` |

No behavior, ceiling value, or payload rewrite changed. Declaration set 22→22;
the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

`ForwardOpenAI` calls the normalisers; the normalisers never call the forward
path. That direction is what makes the split safe — the new file has no
dependency on the streaming machinery, so it can be read and tested without
opening a socket.

### What was attempted and rejected

I first tried to extract `sseStream`'s `if !translate` branch (103 lines) into a
helper. The branch closes over **eight** live locals — `upstream`,
`toolNameMap`, `liftAliases`, `ctx`, `ttft`, `startTime`, `buf` and the
`flusher` interface. The compiler rejected the attempt with seven errors, and
the signature would have had to reproduce all of them, `net/http.Flusher`
included. That is not a seam; it is the same function wearing a second name.
`sseStream` (186 lines) stays whole.

Refs #1516
