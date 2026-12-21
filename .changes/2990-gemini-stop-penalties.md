### fix(translator): carry stop and penalties into Gemini generationConfig

- `TranslateOpenAIToGeminiWithSession` named only model/messages/temperature/max_tokens/top_p/top_k/... in its request struct, and the request is rebuilt field by field — so `stop`, `frequency_penalty` and `presence_penalty` never reached the Gemini upstream. They now decode into `stopSequences` (string-or-array, reusing the `claudeStopSequences` validator) and `frequencyPenalty` / `presencePenalty` inside the non-Gemini-4 generationConfig gate alongside temperature (#2939).
- A request without them still marshals without the keys.
