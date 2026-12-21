### feat(providers): Sidehop API key provider

- Sidehop (`sidehop`, https://sidehop.com) joins the API-key providers over the OpenAI-compatible Chat Completions endpoint (`https://api.sidehop.com/v1/chat/completions`) with one bearer key, serving open-weight and uncensored models (DeepSeek, Kimi, GLM, Qwen, gpt-oss, Gemma and others).
- Static catalog of the 33 chat models listed by `GET https://api.sidehop.com/v1/models`, with each model's context window and tool support taken from that feed. The three models without tool calling are declared `tools: false`.
