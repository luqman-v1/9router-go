### fix(kiro): translate OpenAI reasoning_effort into thinking budgets

- A Kiro request carrying `reasoning_effort` (low/medium/high, plus minimal/xhigh/max) now ships `additionalModelRequestFields.thinking.budget_tokens` (1024/8192/24576, clamped to the 32000 ceiling) instead of losing the tier in the thinking pass. Kiro answers 200 with no reasoning content for `thinking.type: "adaptive"` or `output_config.effort`, so only an enabled budget reaches the client.
- No `reasoning_effort` → nothing injected; legacy 4.5-and-older Kiro models and the GPT-5.6 `reasoning.effort` path are unchanged.
- Ports decolua/9router `3e57bfc2`. Budget bounds `16000`/`32000` and the level→budget table reuse the existing `internal/thinking` values rather than a second copy.
