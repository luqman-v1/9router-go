### fix(kimi): route Moonshot platform API keys to the platform endpoint

- A Moonshot platform API key (any credential that is not an `sk-kimi-` Kimi Code key) now travels to `api.moonshot.ai` — chat to `/v1/chat/completions`, Responses to `/v1/responses` — instead of the coding endpoint that rejects it with 401. Kimi Code keys and OAuth connections keep their endpoints byte for byte.
- The dashboard connection test proves a platform key with `GET https://api.moonshot.ai/v1/models` (bearer) instead of probing the coding endpoint that can never accept it.
- Upstream parity: decolua/9router `107ee2be`.
