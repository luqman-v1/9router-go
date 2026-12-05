### refactor(providers): split the provider registry from the config and policy helpers

`internal/providers/providers.go` was 1734 LOC. Of that, **1216 lines were a
single value**: the `KnownProviders` map, one entry per provider with its
base URL, auth scheme, format, static headers and doc comments. Every function
in the file was under 40 lines and none of them touched the map's contents.

| File | LOC | Domain |
|---|---:|---|
| `providers.go` | 209 | `ProviderConfig`, `AnthropicAPIVersion`, the auth-scheme const block, `BedrockModelFamily`, `IsGeminiNative`, `IsGeminiOpenAICompat`, `WithStaticHeader`, `WithoutStaticHeader` |
| `providers_known.go` | 1224 | `KnownProviders` — the registry table, moved verbatim with its per-provider comments |
| `providers_models.go` | 102 | `modelsListURL`, `modelsListHeaders`, `ModelsListHeaders`, `ModelsListURL` |
| `providers_headers.go` | 149 | `AnthropicBetaRedactThinking`, `WithoutBetaFlag`, `MergeAnthropicBeta`, `WithHeader`, `MergeHeaderOverrides`, `ApplyHeaderOverrides`, `WithAnthropicBeta` |
| `providers_policy.go` | 83 | `RetryableStatusCodes`, `RetryModelScopedError`, `PreservesCacheControl`, `StrictReasoningRemoving`, `BindsConversations`, `IsLocalByDesign`, `ResolveStallTimeout` |

`providers_known.go` stays above the review band on purpose: it is a pure data
table where the line count *is* the information, and chopping it would split
one map literal across files for no reader benefit. That is the documented
exemption for generated/data-heavy files, not an exception invented here.

No behavior, key, URL, header or signature change. Declaration set 26→26; the
non-blank line multiset is identical apart from the four extra
`package`/`import` headers. `cat providers_known.go` after the move diffs
clean against the original range apart from its header.

Refs #1516
