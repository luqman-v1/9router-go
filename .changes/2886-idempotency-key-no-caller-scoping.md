### fix(middleware): scope idempotency keys by authenticated caller

- The idempotency replay store is now keyed by the authenticated caller's key id plus the client's `Idempotency-Key` (`apiKeyObj.ID + ":" + clientKey`), so two tenants sending the same key — or a pre-seeded low-entropy `X-Request-Id` — inside the 5s window can no longer exchange stored responses, including up to 1 MB of another key's response body.
- The middleware moved from the global stack into the engine group behind `RequireApiKey`, so it can see the caller: unauthenticated requests (the dashboard SPA, which stamps neither header) skip the layer entirely, and a rate-limited or guardrail-refused write is never captured as a response to replay.
- Verified with `TestIdempotencyKeyScopedByCaller` (key A's stored 200 body never replays to key B, key A's own retry replays with `Idempotent-Replay: true`, unauthenticated duplicates run fresh; fails on base with `key B's request replayed key A's stored response`).
