### feat(providers): Sidehop API key provider

- Sidehop (`sidehop`, https://sidehop.com) joins the API-key providers over the OpenAI-compatible Chat Completions endpoint (`https://api.sidehop.com/v1/chat/completions`) with one bearer key, serving open-weight and uncensored models (DeepSeek, Kimi, GLM, Qwen, gpt-oss, Gemma and others).
- Live model list: the registry entry sets `ModelsFetcher` and `PassthroughModels`, so models added at `GET https://api.sidehop.com/v1/models` show up without a release. The 33 chat models it listed when this entry was added stay as the static fallback, with each model's context window and tool support taken from that feed. The three models without tool calling are declared `tools: false`.
- `jev-1.14` is in the live feed but is served on `/v1/decisions`, not chat completions, so it is left out of the static catalog.
