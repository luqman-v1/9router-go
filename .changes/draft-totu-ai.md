### feat(providers): TOTU AI BYOK provider

- TOTU AI (`totu-ai`, totu-ai.com) joins the API-key providers: one bearer key reaches every model id the NewAPI gateway sells, addressed provider-prefixed (`openai/gpt-5`, `anthropic/claude-opus-4.8`, `google/gemini-3.6-flash`, …). The keyed `/v1/models` feed is the live catalogue and any id the account holds is accepted (`passthroughModels`), so the three seed rows stay a hint.
- `totu` resolves as a second spelling of the provider id, so `totu/<model>` routes the same way.
- Ported from 9router-pro v0.5.109-pro.16 (TOTU AI registry entry). Upstream parity was not verified against decolua/9router — the entry is Pro-side.