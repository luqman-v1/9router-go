### feat(providers): Hopscotch BYOK provider

- Hopscotch (`hopscotch`, https://hopscotchlabs.ai) joins the API-key providers: one bearer key reaches 500+ models under pinned `provider/model` ids (for example `z-ai/glm-5.3`) over the OpenAI-compatible Chat Completions endpoint (`https://api.hopscotchlabs.ai/v1/chat/completions`), with live catalogue discovery via `GET https://api.hopscotchlabs.ai/v1/models` (needs the key).
