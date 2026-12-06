### refactor(chat): split the Messages lane out of the chat handler

`internal/handlers/chat/chat.go` was 736 LOC and carried two HTTP surfaces:
the OpenAI Chat Completions lane and the Anthropic Messages lane. The Messages
lane is a different wire — different client dialect, different translation
decision, different dispatch — so it now has its own file.

| File | LOC | Domain |
|---|---:|---|
| `chat.go` | 440 | Chat Completions lane, capacity adapter, Responses-compact and Ollama routes |
| `chat_messages.go` | 322 | POST /v1/messages: model resolution, Claude-format passthrough, combo and single-model dispatch |

296 lines moved verbatim in the same package (`HandleMessages` and
`handleMessagesSingleModel`). No signature or behaviour change: the Claude
passthrough decision, the beta-header forwarding, the `stream_options`
injection and the combo dispatch order are unchanged.

Verification:

```
go build ./...
go test ./internal/handlers/chat/... -count=1 -timeout 1800s -p 1   # 2264 pass
go test ./... -count=1 -timeout 1800s
go vet ./internal/handlers/chat/...
```

Refs #1516
