## User-visible effect

A provider account that answers **HTTP 402 (billing/spend exhausted)** is now held out of rotation for the billing window instead of the generic quota cooldown, and comes back as soon as the balance is actually available again.

Before: a topped-out balance landed in `KindQuotaExhausted` with the account-scope cooldown like any other quota error — a bare 402 parked the account for the generic 2-minute rule (or the 1-hour quota cooldown when the prose matched), so the account re-entered rotation and burned requests on guaranteed 402s, adding latency to every retry cycle for other users of the combo. A topped-up balance bought in the vendor app went unnoticed until the stored deadline expired.

After: the account waits out a **24-hour hold-out** (a billing cycle, not a rate-limit window), measured from the response's reset hint when the response carries one (Retry-After header or a documented body reset field such as `resets_at` / `retry_after`, capped at 31 days — a billing cycle is monthly at most). A healthy usage read from the dashboard (`GET /api/usage/{connectionId}`) releases the hold early, so a top-up made outside the gateway puts the account back on the next request.

## Source reference

9router-pro release `v0.5.109-pro.33` — **"Billing-exhausted 402 hold-out (XRouter #57)"**: *"an HTTP 402 from a topped-out provider now holds the account out of rotation on a 24-hour cooldown … The account returns automatically on first success after a top-up."* Pro is a sanctioned **operator-behaviour** reference only (AGENTS.md §1): this PR ports the operator-visible behaviour and cites the tag — it is **NOT upstream parity** (no decolua commit is being mirrored here).

## Verification (real RED → GREEN)

RED on a pristine detached worktree at `origin/main` (`git worktree add ../9rt-base-402 --detach origin/main`, test files copied in unchanged, tip `55e2cbad9`):

```
$ go test ./internal/handlers/chat/ -run 'Test402Holdout' -count=1
--- FAIL: Test402HoldoutUsesBillingWindowNotQuotaCooldown (0.00s)
    quota_402_holdout_test.go:30: 402 hold-out = 1h0m0s, want the 24h billing window (generic quota cooldown = 1h0m0s)
--- FAIL: Test402HoldoutHonorsResetHint (0.00s)
    quota_402_holdout_test.go:42: 402 hold-out with Retry-After = 1h0m0s, want 48h
--- FAIL: Test402HoldoutCapsHostileHint (0.00s)
    quota_402_holdout_test.go:63: 402 hold-out with hostile hint = 1h0m0s, want the 31d cap
FAIL
FAIL	9router/proxy/internal/handlers/chat	0.030s

$ go test ./internal/handlers/dashboard/ -run 'TestGetConnectionUsageReleases402Holdout' -count=1
--- FAIL: TestGetConnectionUsageReleases402Holdout (0.94s)
    --- FAIL: TestGetConnectionUsageReleases402Holdout/healthy_quota_releases_the_402_hold-out (0.04s)
        usage_release_holdout_test.go:107: model locked = true, want false
FAIL
FAIL	9router/proxy/internal/handlers/dashboard	0.966s
```

GREEN with the port (touched packages only):

```
$ go test ./internal/handlers/chat/ -run 'Test402Holdout' -count=1 -v
--- PASS: Test402HoldoutUsesBillingWindowNotQuotaCooldown (0.00s)
--- PASS: Test402HoldoutHonorsResetHint (0.00s)
--- PASS: Test402HoldoutCapsHostileHint (0.00s)
--- PASS: Test402HoldoutLeavesOther4xxUnchanged (0.00s)
ok  	9router/proxy/internal/handlers/chat	0.025s

$ go test ./internal/handlers/dashboard/ -run 'TestGetConnectionUsageReleases402Holdout' -count=1 -v
--- PASS: TestGetConnectionUsageReleases402Holdout (1.00s)
    --- PASS: .../healthy_quota_releases_the_402_hold-out (0.05s)
    --- PASS: .../exhausted_window_keeps_the_hold-out (0.28s)
    --- PASS: .../429_park_is_not_released_by_the_402_lane (0.36s)
    --- PASS: .../no_recorded_error_keeps_the_hold-out (0.31s)
ok  	9router/proxy/internal/handlers/dashboard	1.063s
```

The dashboard test drives the real route (`GET /api/usage/{connectionId}`) against a seeded SQLite row and a fake GLM quota endpoint, then asserts the row state.

Also: `gofmt -s -w` clean on touched files; `golangci-lint run --new-from-rev=origin/main ./internal/handlers/chat/... ./internal/handlers/dashboard/... ./internal/providers/...` → `0 issues.`; full `go test` for the three touched packages green — `ok 9router/proxy/internal/handlers/chat 290.473s`, `ok 9router/proxy/internal/handlers/dashboard 58.185s`, `ok 9router/proxy/internal/providers 0.912s`. One honesty note: the first combined chat run failed while a sibling session's `go test ./internal/proxy/executor/` was running concurrently on this host (the run's log tail was truncated, so the failing test's name was not captured); a solo `-count=1` re-run of the whole chat package passes clean. All six `CROSS_TARGETS` build with cgo off against a real (copied, not symlinked) `web/dist`.

## Behaviour notes

**Hold-out window** (chat rotation lane, `retryableCooldownSec` — both the single-account and combo fallback paths route through it):

- 402 with a usable reset hint → the hint (Retry-After header, google.rpc RetryInfo, Kiro ms carriers, or body fields `resets_at` / `resetsAt` / `retry_after` / `retryAfter` / `retry_after_ms` / `retryAfterMs` and their `error.`-nested forms — the carriers `retryAfterWait` already reads). A hint longer than the fallback extends the hold; a hostile hint is capped at 31 days.
- 402 without a hint → the 24-hour billing window. Never the generic quota cooldown (1h) and never the 2-minute status rule; the 402 branch deliberately bypasses `maxCooldownFor`'s 2h rate-limit ceiling.
- The hold is written to the same store every park uses (`LockConnectionRateLimit` → `rateLimitedUntil` + per-model locks) — no new store.

**Release path** (`releaseBillingHoldoutOnUsage` on every successful usage read, mirroring the sibling hook `releaseRateLimitLocksOnUsage`, PR #2342 — same store, no duplication): releases on recorded-last-error **402 only**, when the payload shows quota capacity (≥1 measured window, none exhausted), and re-reads the row afterwards so a 402 that lands while the read is in flight keeps its hold. Clears the per-model locks and the account park (`ClearConnectionModelLocks` + `ClearConnectionRateLimit`, which also resets `status`/`backoffLevel`/`lastError`).

**Untouched on purpose**:

- Other 4xx handling unchanged (test-pinned: a 400 keeps its base cooldown; 429 keeps its Retry-After reading).
- Model-scoped 402s keep their lane: the Zen "insufficient account funds" carve-out (`isModelScopedError`) still locks the model, not the account (`TestModelScoped402_FundsRequiredDoesNotBlockFreeModels` green).
- The escalating account-ban ladder still overrides the window when a 402's prose reads as a deactivation (`LooksLikeAccountDeactivated`) — pre-existing behaviour.
- `errclass` classification is unchanged: 402 still reads `KindQuotaExhausted` / `ScopeAccount` (~classify.go:150); only the rotation layer's window moved.
- Media lanes (`internal/handlers/media/*`) keep their per-model 2-minute locks on 402 — they have no account park, no reset-hint machinery and no usage-read release path, so the hold-out is scoped to the chat rotation lane where all three exist.
- The generic 402 text rules ("payment required" → 1h, quota prose → 1h) are unchanged in the rule table; for a 402 the chat lane's branch replaces whatever base they produced. Non-402 statuses that match those rules behave exactly as before.
- Pro's GitHub carve-out ("generic GitHub 402s stay model-scoped for 2 minutes; only monthly-exhaustion text locks the whole account until the next UTC month") is **not** ported: this repo has no GitHub 402 lane and the task pins "other 4xx handling unchanged". The one model-scoped 402 carve-out this repo has is preserved as-is.

Known shortcut (same shape as #2342's): the release gate keys on the recorded last error status, so it drops all of a connection's model locks rather than only the 402-derived ones; the 402 gate keeps unrelated verdicts (401/403 strikes, 429 windows) out. The 429 lane's release logic is deliberately not duplicated here — that is PR #2342's hook, and the local `connectionLastErrorStatus` reader mirrors its `db.ConnectionErrorStatus` (dedupe once #2342 lands to avoid a cross-PR conflict in `internal/db/accounts.go`).

## Breaking changes

None.
