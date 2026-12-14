### feat(providers): OrcaRouter BYOK provider

- OrcaRouter (`orcarouter`, api.orcarouter.ai) joins the API-key providers: one bearer key reaches every upstream model, addressed by a provider-prefixed id (`openai/gpt-5`, `anthropic/claude-opus-4.8`, `google/gemini-3.6-flash`, …). A keyed `/v1/models` feed is the live catalogue, and any prefixed id an account holds is accepted (`passthroughModels`), so the six seed rows stay a hint rather than a snapshot.
- `orca` resolves as a second spelling of the provider id, so `orca/<model>` routes the same way.
- Ported from 9router-pro v0.5.109-pro.16 (OrcaRouter registry entry). Upstream parity was not verified against decolua/9router — the entry is Pro-side.