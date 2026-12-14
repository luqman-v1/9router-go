### fix(claude-settings): guard ANTHROPIC_AUTH_TOKEN from router-managed writes

- `POST /api/cli-tools/claude-settings` no longer overwrites an `ANTHROPIC_AUTH_TOKEN` already present in `~/.claude/settings.json`: an operator's hand-configured token (direct-Anthropic workflow) or an earlier config survives a managed write; the router's key is only written when the token is absent or empty.
- Ported from upstream `c4690307` (same-surface claude-settings route). Reset still clears the token, so replacing it stays: clear (or reset), then re-apply. All other managed edits (base URL, tiers, onboarding, auto-compact, model) apply unchanged.
