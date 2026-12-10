### media

- A successful TTS/media request now clears the stale unavailable state a connection carries (upstream decolua/9router#688441c9): the per-model lock, the account-scoped cooldown (`rateLimitedUntil`, `lastError`, `status=error`) and the ban-failure streak, mirroring the chat lane's success bookkeeping through the shared `clearMediaAccountStateOnSuccess`. Probe traffic is excluded — one click of Test must not erase the backoff the operator relies on, while `UpdateConnectionLastUsed` still runs.
