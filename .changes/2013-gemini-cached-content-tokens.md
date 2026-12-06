### fix(translator): report cached prompt reads to Gemini SDK clients
`ChatResponseToGemini` and `ChatChunkToGemini` dropped
`usage.prompt_tokens_details.cached_tokens` from the Chat upstream payload, so
the Gemini-compatible `usageMetadata` carried no `cachedContentTokenCount` and a
Gemini SDK client could not observe a cache read the gateway had already been
told about.
| Function | Change |
|---|---|
| `ChatResponseToGemini` | read nested `prompt_tokens_details.cached_tokens`, emit `cachedContentTokenCount` |
| `ChatChunkToGemini` | same read on the final chunk that carries `finish_reason` and `usage` |

Presence is tracked at two levels: the outer nil is "no details object (or JSON
`null`)", the inner nil is "details present but no `cached_tokens` (or `null`)".
Only a non-nil inner pointer is an explicit count, so an explicit `0` stays
visible while an absent, `null` or unrelated field stays absent. The flat
`usage.cached_tokens` shape is the Responses form and is deliberately not read:
no Go Chat producer emits it. `promptTokenCount`, `candidatesTokenCount` and
`totalTokenCount` are unchanged — the cache read is a subset of the prompt, and
pricing/accounting is untouched.
Verification:
```
go vet ./internal/translator/...
go test -race -count=1 ./internal/translator/...              # ok, 34.5s
go test -count=1 -run TestChatResponseToGeminiCachedContentTokenPresence ./internal/translator/
# base (gemini_client.go @ upstream/main): FAIL — cachedContentTokenCount absent, want 800 / want 0
# head: PASS — 8 subtests (positive, explicit zero, empty details, unrelated field, null value, null object, absent, flat field)
```
Upstream reference: new-api `main@c53dcf3356` (#8333).
Refs #2007