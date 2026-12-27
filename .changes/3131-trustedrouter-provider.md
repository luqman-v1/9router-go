### feat(providers): TrustedRouter BYOK provider

- TrustedRouter (`trustedrouter`, https://trustedrouter.com) joins the API-key providers: one bearer key reaches models from many makers (DeepSeek, Claude, GPT, Gemini, GLM, Kimi, Qwen, MiniMax) over the OpenAI-compatible Chat Completions endpoint (`https://api.trustedrouter.com/v1/chat/completions`), with live catalogue discovery via `GET https://api.trustedrouter.com/v1/models` (public, no key). Model ids carry the maker prefix, e.g. `deepseek/deepseek-v4-flash`.
