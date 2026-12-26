### fix(providers): refresh CodeBuddy model caps from the live product-config catalog

- CodeBuddy's `/v3/config` payload is now fetched on the live-catalog refresh (dashboard Sync Models + the daily background sweep) with the connection's own credentials, and the feed's `maxInputTokens`/`maxOutputTokens` overlay the frozen 2026-09-30 caps snapshot for both `codebuddy-cn` and `codebuddy-intl` (aliases `cd`/`cbcn`/`cbai`) via the existing live token-limits table (#3121, upstream decolua/9router da8c56684).
- A failed or rejected fetch publishes nothing: the snapshot keeps answering (fail-open), and a model the feed stops listing loses its live row so a stale window cannot pin forever.
- Chat-model filtering follows upstream: `default`, media-only entries (no token limits) and the 11102-rejected ids (`glm-5.0`, `glm-4.7`, `hy4-preview-x`) stay out of the published list; `kimi-k2.8-preview` keeps its effective 300k default window.
