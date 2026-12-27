### fix(chat): HMAC the in-memory usage/catalog/guard/stripe hash keys

- Added `internal/keyedhash` (HMAC-SHA256 under a random per-process key) and moved the in-memory derivations of `claudeUsageKey`, the MiniMax live-catalog cache key, the Antigravity 429 refusal fingerprint, the Claude thinking seen-signature keys and `freePiStripe` onto it. Clears CodeQL `go/weak-sensitive-data-hashing` alerts #6, #7, #9, #14, #15, #163, #41.
