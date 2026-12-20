### fix(grok): estimate grok-web prompt tokens from the request, not the answer

- Estimate the prompt side of `grokCollectToClient`'s usage block from the request the client sent — `translator.PromptEstimateFromContext(req.Ctx)` when the lane seeds one, else the request body — instead of from the accumulated answer text, which billed a 10k-token prompt with a one-line answer as ~2 prompt tokens.
- Report `completion_tokens` from the answer text and `total_tokens` as prompt + completion, instead of reporting both sides as the same number and doubling it.
- Add `grok_web_stream_test.go` covering a large request with a short answer: prompt ≈ request size / 4, completion = answer / 4, prompt > completion, total = prompt + completion.
