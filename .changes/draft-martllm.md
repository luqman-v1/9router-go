### feat(providers): MartLLM BYOK provider

- MartLLM (`martllm`, https://martllm.com) joins the API-key providers: one bearer key reaches chat models from many makers (DeepSeek, GLM, Qwen, Kimi, Claude, Gemini) over the OpenAI-compatible Chat Completions endpoint (`https://api.martllm.com/v1/chat/completions`), with live catalogue discovery via `GET https://api.martllm.com/v1/models` (public, no key). Model ids carry the maker prefix, e.g. `deepseek/deepseek-v4.1-flash`.
