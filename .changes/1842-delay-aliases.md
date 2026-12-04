### Added

- Support the snake_case rate-limit delay aliases `retry_delay` and `quota_reset_delay` alongside the existing `retryDelay` and `quotaResetDelay` in Google RPC error details and metadata. An existing valid camelCase value is selected before any snake_case fallback, and the existing cooldown bounds and 5s..2h clamps still apply. Ported from merged upstream `router-for-me/CLIProxyAPI@251c401d951a18cd7d91f216ca08301cacb63126` (ancestor of `origin/main`).
