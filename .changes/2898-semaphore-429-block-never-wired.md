### 🐛 Resilience: an upstream 429 now holds the account's gate

- A 429 from an upstream is per-account throttling, but the handler dropped it: `BlockAccount` — built for exactly this case — had no request-path caller, so the throttled account kept taking new requests and queued requests kept piling onto it.
- On a 429 the chat forward path now holds that account's semaphore gate for the upstream's own `Retry-After` (clamped to the shared 1 h ceiling, ~30 s fallback when the header names no usable wait). Queued and future requests for the account wait out the window instead of piling on; the provider breaker is charged nothing, so every healthy account sharing the provider keeps serving.
- Verified with `TestResilience429HoldsAccountGate` (gate blocked, next admit held, breaker closed) and `TestResilience429ClampsUpstreamRetryAfter` (Retry-After honoured, fallback, clamp).
