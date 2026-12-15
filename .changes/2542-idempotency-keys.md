### feat(api): idempotency keys for /v1 writes

Ports the OmniRoute idempotency contract (`src/lib/idempotencyLayer.ts`, reference repo `diegosouzapw/OmniRoute`) to the engine's write routes. Behaviour port only; the store, its bounds and the streaming carve-out are this repo's own.

- `internal/middleware/idempotency.go` — `Idempotency-Key` first, `X-Request-Id` as the fallback; a bounded TTL store replays a completed response while the window is open; a duplicate arriving while its write runs waits on that write (30s ceiling) instead of calling the provider again.
- Failure semantics: the write's own status is replayed verbatim; an event stream, an oversize body and a panicking write are never stored, and the layer fails open so the next request runs fresh.
- Settings → `idempotencyWindowMs` overrides the contract's 5s default; `0` disables the layer.
- Mounted on the gateway router above the recovery middleware, so a crashing write releases its key instead of being captured for replay. It arms on POST/PUT and only for a request that carries one of the two headers, so it is inert for every client that does not opt in — the dashboard SPA stamps neither.