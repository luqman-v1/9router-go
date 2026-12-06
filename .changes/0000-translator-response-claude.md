### refactor(translator): split the Claude response translator by lane

`internal/translator/response.go` was 873 LOC and mixed three Claude response
lanes in one file: the content-block primitives, the non-streaming translation,
and the per-session streaming translation.

| File | LOC | Domain |
|---|---:|---|
| `response_blocks.go` | 243 | thinking/text/tool block primitives, terminal pair, DSML buffer split |
| `response_message.go` | 223 | non-streaming OpenAI → Claude Messages translation |
| `response_stream.go` | 437 | streaming OpenAI SSE → Claude SSE translation, session state, close path |

859 lines moved verbatim in the same package; `response.go` is removed. No
signature or behaviour change: the same exported entry points
(`TranslateOpenAIToClaude`, `TranslateOpenAIToClaudeStream`,
`TranslateOpenAIToClaudeStreamSession`, `EnsureStreamClosed`,
`IsClaudeMessageBody`) keep their behaviour, including the deferred terminal,
the DSML split-tag hold-back and the truncated-JSON fragment retention.

Verification:

```
go build ./...
go test ./internal/translator/... -count=1 -timeout 900s   # 1480 pass
go test ./... -count=1 -timeout 1800s
go vet ./internal/translator/...
```

Refs #1516
