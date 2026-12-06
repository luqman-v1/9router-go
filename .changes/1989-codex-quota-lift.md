### fix(codex): a fresh unlimited snapshot lifts a cached usage-limit block

A Codex `usage_limit_reached` 429 is cached until its `resets_at`, and
`codexApplyActiveBlock` re-asserted that block over every later reading. When
the window was freed **out of band** (a reset credit consumed in the Codex app)
nothing cleared the lock early: a single-account setup stayed degraded for
hours, and a multi-account one paid a wasted upstream round-trip per request
rediscovering a limit that no longer existed.

- `codexquota.LimitReached` becomes `*bool`. Absent and explicitly `false` are
  different signals; without the pointer a healthy snapshot that merely omits
  the field would clear a real block, reintroducing the bug in reverse.
- A fresh snapshot reporting no limit sets `LimitLifted` and the cached block is
  dropped. A cache hit never clears it.
- The re-assert follows the blocked width only, so a stale weekly value cannot
  re-assert over another width's clear reading.
- `filterCodexQuotaExhausted` re-probes when every row is parked (throttled,
  fail-open on error) instead of burning a request on the known-dead account.

Verification:

```
go test ./internal/handlers/chat/ -run CodexQuota -count=1   # red on neutralised fix, green after
go test ./internal/handlers/chat/ -count=1                   # ok, 158.9s
go test ./internal/codexquota/ -count=1                      # ok
```

Closes #1970
