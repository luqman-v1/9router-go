### fix(semanticcache): response_format and n now reach the cache key

- Added `ResponseFormat` (raw JSON) and `N` to the decoded `OpenAIRequest` and
  folded both into `BuildCacheKey` alongside `stop`/`max_tokens` — a
  `json_object` request can no longer be served the plain-text body cached for
  its field-less twin.
- Absent fields write nothing, so every key that predates this change is
  unchanged.
- Pinned by `TestBuildCacheKey_SeparatesResponseFormatAndCount` and the
  end-to-end miss in `TestSemanticCache_ResponseFormatMustMiss` (RED on the
  pre-fix tree, GREEN here).
