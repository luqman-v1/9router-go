### fix(translator): report cached prompt reads to Gemini SDK clients
`ChatChunkToGemini` dropped `usage.prompt_tokens_details.cached_tokens` from the
Chat upstream payload's final chunk, so the Gemini-compatible `usageMetadata`
carried no `cachedContentTokenCount` and a Gemini SDK client could not observe a
cache read the gateway had already been told about. The non-stream
`ChatResponseToGemini` path is intentionally left unchanged — it is not part of
this PR's scope (upstream merged #2020 covers that lane separately).

| Function | Change |
|---|---|
| `ChatChunkToGemini` | read nested `prompt_tokens_details.cached_tokens` on the final chunk that carries `finish_reason` and `usage`, emit `cachedContentTokenCount` |

Presence follows the details object: when `prompt_tokens_details` is present
and non-null, emit `cachedContentTokenCount` from its integer `cached_tokens`
field. Missing, null, or explicit-zero `cached_tokens` therefore emits `0`; an
absent or null details object omits the key. The flat
`usage.cached_tokens` shape is the Responses form and is deliberately not read:
no Go Chat producer emits it. `promptTokenCount`, `candidatesTokenCount` and
`totalTokenCount` are unchanged — the cache read is a subset of the prompt, and
pricing/accounting is untouched. The chunk path reuses the shared
`PromptTokensDetails` type from `internal/translator/types.go`.

Verification:
```
go vet ./internal/translator/...
go test -race -count=1 ./internal/translator/...              # ok
go test -count=1 -run TestChatChunkToGeminiCachedContentTokenPresence ./internal/translator/
# base (gemini_client.go @ upstream/main): FAIL — cachedContentTokenCount absent, want 800 / want 0
# head: PASS — 5 subtests (nested positive, inner missing, explicit zero, null details, absent details)
```
Upstream reference: new-api `main@c53dcf3356` (#8333).
Refs #2007
