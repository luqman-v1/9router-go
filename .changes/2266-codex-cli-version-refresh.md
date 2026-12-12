### Added
- Background refresher resolves the latest `@openai/codex` (and `@anthropic-ai/claude-code`) from the npm registry every 6h (retry 10m after a failure) and stamps it into the `codex_cli_rs/x.y.z` User-Agent and `version` header. Versions below the bundled constant or not plain x.y.z are ignored. Upstream parity: none, 9router-go addition (#2263).
