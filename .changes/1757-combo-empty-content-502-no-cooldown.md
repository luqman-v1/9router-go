### Combo: a classified pre-output 502 must not cool a healthy account

- A combo member that fails with `502` and a structured `error.code` of
  `empty_content`, `STREAM_EARLY_EOF` or `STREAM_READINESS_TIMEOUT` produced no
  output before its first token. That is a verdict on the attempt, not on the
  credential or the model, but the combo cooldown path read the bare `502` and
  wrote both a per-model lock (`providers.ModelCooldownSec`) and an
  account-scoped `rateLimitedUntil`, parking a healthy account for the rest of
  the window. A single request that walked three healthy accounts parked all
  three.
- `internal/handlers/chat/combo_fallback.go` adds `isClassifiedEmptyContentError`
  (structured `error.code` only, never prose, and never a `Local` refusal) plus
  the `comboSkipClassifiedEmptyContent` / `skipClassifiedEmptyContent` gates, and
  `recordModelCooldown` returns early for the same shapes. The connection is
  still excluded for the rest of the pass, so the turn does not re-dial it; the
  next request selects it again. Ported from OmniRoute `main` `332e93b95`
  (`open-sse/services/combo/emptyContentRetry.ts`, `comboPredicates.ts`) as
  prior art, not decolua parity.
- An ordinary `502` keeps its existing lock and cooldown, a `Local` refusal keeps
  its existing exclude-only handling, and the repeat-pass retry budget is
  untouched: a classified fault carries no `Retry-After`, so no pass is repeated
  on it, while a `429` still earns its bounded pass.
- Verified with `go test ./internal/handlers/chat/` (all pass), focused
  `-race` over the new and neighbouring cooldown tests, `go vet` and `gofmt`.
