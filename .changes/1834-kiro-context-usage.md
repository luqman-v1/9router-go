### fix(executor): report Kiro's real context fill instead of a body-size guess
**Kiro usage carried an input figure the gateway invented.**
Kiro's EventStream sends no token counts and no cache figures. Two events the
executor dropped are the only real signals it offers: `contextUsageEvent`
(the share of the model's context window the turn filled) and `meteringEvent`
(the cost in credits). Without them the usage row fell back to
`len(requestBody)/4`, which reported a 362k-token turn as 577k — about 60%
high — and left the dashboard's context meter meaningless for this provider.

`handleKiroStream` now reads both. PromptTokens comes from
`contextUsagePercentage` × the model's catalog context window; completion
stays the response-text estimate. Credits reach the log only: the usage
tables have no column for them.

`kiroRequestModel` reads the model from the request body when `ModelName` is
empty, which is how the live chat path calls the executor — without it the
catalog lookup ran with an empty model and the context window came back as 0,
leaving every Kiro turn at `input_tokens=0`.

Verified: `TestHandleKiroStream_ContextUsageBecomesPromptTokens` pins the
25%-of-window case against the real catalog entry;
`go test ./internal/proxy/executor/ -count=1` green.
