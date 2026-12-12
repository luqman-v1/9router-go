### Preserve strict OpenAI tool schemas

- Run Gemini schema cleanup only for upstreams whose resolved wire format is Gemini OpenAI-compatible; preserve `additionalProperties: false` for OpenAI Chat Completions and Responses schemas regardless of provider ID.
- Cover wire classification and the fallback request sent upstream with regression tests.
- Verified with `go test ./internal/handlers/chat -run 'Test(ShouldSanitizeOpenAITools|FallbackForwardPreservesStrictAdditionalProperties)$' -count=1`.
