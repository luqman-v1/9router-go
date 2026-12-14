### fix(cli): default Claude Code Sonnet to claude-sonnet-5-5

- `9router connect --tools claude` now writes `ANTHROPIC_DEFAULT_SONNET_MODEL=cc/claude-sonnet-5-5` when no flag or server tier pins Sonnet, so a fresh connect no longer leaves Claude Code on `claude-sonnet-4-5-20250929`, which retires 2026-11-30.
- A `--sonnet` pin or a server-supplied tier still wins, and a hand-written `ANTHROPIC_DEFAULT_SONNET_MODEL` in `~/.claude/settings.json` is never replaced — the default only fills a missing key.
- Ports decolua/9router 201f4700. No other tier changes.
