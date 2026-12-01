### fix(chat): gate synthesized combo retry metadata to rate-limit terminals

- A fully-failed combo pass decorates its terminal error with a retry window
  synthesized from the pass-wide `earliest` `Retry-After` — the **minimum**
  across every member, tracked by `passRetry.note`. The terminal error is
  chosen independently (`combo.go`: the first request-scoped 400/404/422, else
  the last failure), so a config-class terminal inherited the reset window of a
  different, genuinely rate-limited member. The client was told to wait out a
  quota window for a request whose parameter was wrong.
- `passRetry.writeError` now publishes the synthesized window only when the
  terminal status is itself rate-limit-class (`429`, `503`), via the new
  `isRetryAfterEligibleStatus`. A config-class terminal is forwarded with its
  own message and no `Retry-After` header, `reset_at`, `retry_after` or
  `(reset after …)` suffix.
- Genuine rate-limit behavior is unchanged: a 429/503 terminal still carries
  the earliest window the pass collected, and a real upstream `Retry-After`
  header on a non-combo path is still forwarded untouched. Cooldowns,
  `comboLockRetryable`, `recordModelCooldown` and request-scoped terminal
  selection are untouched — this gates the response projection only.
- Verified red/green on `TestComboFinalNonRateLimitErrorHasNoBorrowedReset` and
  `TestComboFinalRateLimitErrorKeepsReset`
  (`internal/handlers/chat/combo_exhausted_test.go`): with the gate removed the
  first test fails on all four borrowed fields (`Retry-After: "150"`,
  `reset_at`, `retry_after: 150`, `missing_project_id (reset after 2m 30s)`);
  with it, both pass. `gofmt -l`, `go vet ./internal/handlers/chat/`,
  `go build ./...`, the full `go test ./internal/handlers/chat/` (175.766s) and
  the focused `-race` run are green.
- Prior art: OmniRoute `main`
  `332e93b95be914b8258ff96f3514ee60b7788c4e`,
  `open-sse/services/combo/unavailableRetryGate.ts` (#8486 Part B), which gates
  the same decoration on `RETRY_AFTER_ELIGIBLE_STATUSES = {429, 503}`. This is
  OmniRoute prior art, **not** `decolua/9router` parity; only the contract is
  ported, the Go implementation is native.
