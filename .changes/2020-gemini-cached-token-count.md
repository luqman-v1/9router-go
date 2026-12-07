### fix(translator): report cached prompt reads to Gemini SDK clients

A Chat upstream reports a prompt cache read nested, as
`usage.prompt_tokens_details.cached_tokens`. `ChatResponseToGemini` decoded only
the three flat usage counts, so a Gemini SDK client calling
`generateContent` through a Chat-shaped upstream never saw
`usageMetadata.cachedContentTokenCount` even though the gateway had the count.

`ChatResponseToGemini` now reads `usage.prompt_tokens_details` and maps its
`cached_tokens` onto `usageMetadata.cachedContentTokenCount`. The prompt,
candidate and total counts are untouched, and the nested object is only mapped:
a flat `cached_tokens`, `cache_creation_*` or `cache_write_tokens` spelling is
still ignored, so no pricing input moves. Absent or `null` details keep the field
off the wire entirely; a details object that arrived reports its count even when
that count is zero, so an explicit cache miss is not read as "not reported".

Refs #2007