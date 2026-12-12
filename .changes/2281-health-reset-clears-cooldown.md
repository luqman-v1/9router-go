### fix(dashboard): health reset clears the account rate-limit cooldown

- **`POST /admin/health/reset` now clears `rateLimitedUntil` and `backoffLevel`**, the fields `LockConnectionRateLimit` writes and the selector skips an account on. It used to clear only `modelLock_*`, so the dashboard reported success while every later request still answered "all in cooldown" until the original window expired. This is what made a switched-to account look unusable after a free-pi `hourly_ceiling`.
- **A ban park (`accountLockedUntil`) is kept.** It climbs the escalating lockout ladder and is released by a successful request or a repaired account, not by an operator's rate-limit reset, so the reset cannot hand a banned account back to rotation.
- Verified: `go test ./internal/db/ -run TestResetProviderHealth`, `go test ./internal/db/`, and `go vet ./internal/db/`.
