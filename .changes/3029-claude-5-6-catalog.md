### Claude Opus 5.6 and Sonnet 5.6 in the catalog

- Port upstream `decolua/9router` `open-sse/providers/registry/claude.js` (merged before v0.6.5): `claude-opus-5-6` and `claude-sonnet-5-6` join the `claude`/`cc` catalog in upstream registry order, with CLAUDE_5_6_CAPS (1M context, 128k output, claude-adaptive thinking that cannot be disabled, PDF, and forcedToolChoice:false which the Claude request builder honours).
- Pricing rows follow upstream pricing.js (opus 4/20, sonnet 2/10).
- Dashboard catalog rows added under the `cc` alias block so `TestDashboardCatalogListsEveryRoutedModel`-style Go↔web parity holds.
- Closes #3024.
