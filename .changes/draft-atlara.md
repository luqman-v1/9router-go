### feat(providers): Atlara BYOK provider

- Atlara (`atlara`, https://atlara.ai) joins the API-key providers: one bearer key reaches open models (DeepSeek, GLM, Qwen) plus Claude, GPT and Gemini over the OpenAI-compatible Chat Completions endpoint (`https://api.atlara.ai/v1/chat/completions`), with live catalogue discovery via `GET https://api.atlara.ai/v1/models` (keyed).
