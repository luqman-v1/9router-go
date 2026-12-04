### refactor(chat): split the HTTP handlers by endpoint family

`internal/handlers/chat/chat.go` was 1431 LOC holding every route the chat
package serves. Split by endpoint family:

- `chat.go` (742) — the inference endpoints: `HandleChatCompletions`,
  `HandleMessages`, `HandleResponsesCompact`, `HandleOllamaChat`, the
  single-model dispatch and the cache-capture writer.
- `chat_models_handlers.go` (427) — the `/v1/models` family:
  `HandleModels`, `HandleModelsInfo`, `HandleModelsByKind`,
  `HandleModelLookup`, `HandleAudioVoices`, and the list-mode/query helpers.
- `chat_system_handlers.go` (319) — operational endpoints: health, version,
  version status, changelog, the three update handlers, and the token
  estimators behind `HandleCountTokens`.

No route, status-code, or payload change. Declaration set 36→36. Lint on the
moved code required three checked-close fixes the baseline hid
(`resp.Body.Close`, `r.Body.Close`, `io.Copy`), each using the form already
present elsewhere in this package.

Refs #1516
