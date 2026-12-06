### Fixed

- Clear stale Codex `usage_limit_reached` locks when `wham/usage` explicitly reports `limit_reached: false`, and probe all-parked Codex connections inside `filterCodexQuotaExhausted` with refresh-interval throttling and fail-open behavior (Closes #1970).
