### fix(chat): return 429 with Retry-After when combo connections are in cooldown or model-locked

- Track active rate-limit and per-model lock cooldown reset timestamps inside getBestConnectionWithContext via a typed connectionsInCooldownError (keeping the pre-existing error message verbatim and excluding OAuth reauth and account-ban parks).
- Surface connectionsInCooldownError and in-loop connectionModelLockUntil skips as HTTP 429 with a Retry-After reset timestamp in both /v1/chat/completions (combo_fallback_chat.go) and /v1/messages (combo_fallback_messages.go) instead of leaving lastErr == nil (which skipped allbackCombos and returned HTTP 502 "all combo models failed: no valid entries").
- Add ConnectionModelLockUntilData in internal/db/accounts.go and regression tests in combo_cooldown_status_test.go covering both client lanes across account cooldowns, canonical per-model locks, allbackCombos, empty-entry 502 preservation, and OAuth reauth parks.
