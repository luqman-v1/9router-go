### feat(gateway): Chaos Mode — one task fanned out to providers

- New OmniRoute-parity Chaos Mode: one task fanned out to the selected providers in `parallel` (independent runs, concurrency 10, successes first) or `collaborative` rounds (each model builds on the previous answer), one result row per provider with status/duration/content-or-error — a provider that fails or has no model never fails the run (#2681).
- Dashboard endpoints `GET/PUT/DELETE /api/chaos/config` and `POST /api/chaos/run` under the dashboard session gate. Config persists in the settings kv under OmniRoute's `chaosModeConfig` key with the same defaults and bounds (`enabled=false`, `parallel`, `timeoutMs=120000`, `maxTokens=4096`, ≤200 overrides, ≤10k prompt); an invalid stored config falls back to defaults.
- Each participant's turn is dispatched in-process through the engine's own `HandleChatCompletions` — the playground's seam — so routing, combos, rate limits and usage accounting are the production paths, and every fan-out turn bills like real traffic.
- New **Chaos Mode** dashboard tab: per-provider participation and model overrides, system-prompt/timeout/max_tokens config, run panel with a per-provider results table and the collaborative summary.
- Default-off: chaos disabled refuses runs with `Chaos Mode is not enabled`, and nothing else changes for requests that never touch the new endpoints.
