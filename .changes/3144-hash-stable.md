### fix(cache): key the stable derived ids with an install-secret HMAC

- Added `internal/keyedhash.StableSum/StableHex/NewHash` (HMAC-SHA256 under the persisted install secret) and moved the semantic-cache key builder, the live-catalogue credential fingerprint, the tokensaver dedup id, headroom `PrefixHash`, `observ.KeyRef`, `SanitizeClaudeToolID` and `claude_messages_normalize`'s tool-id rewrite onto it. Clears 8 `go/weak-sensitive-data-hashing` CodeQL alerts (#160, #162, #38, #165, #166, #22, #170, #25).
