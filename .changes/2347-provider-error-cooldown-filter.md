### feat(providers): error and cooldown filters on the providers list

- `GET /api/providers` (and `/api/providers/client`) accepts `accountStatus=error` and `accountStatus=cooldown`, the two states an operator with dozens of connections actually has to act on. Ported as operator behaviour from **9router-pro `v0.5.109-pro.35`** ("Providers: Error/Cooldown filter"); not upstream parity — the Next.js route has no such filter.
- `error` returns exactly the rows the dashboard already paints red: it reuses `providers.ConnectionStatus` → `providers.StatusVariant`, so `error`, `expired`, `unavailable`, `quota_exhausted` and `reauth_required` are in, and a live throttle (amber) is not — that is the other filter.
- `cooldown` reads no new store. It asks the rotation layer's own question per row, `db.ConnectionBlockedUntil(c.Data)` — the function the force-fallback selector uses — and keeps rows still inside `rateLimitedUntil`, `oauthLockedUntil` or `accountLockedUntil`.
- A per-model lock (`modelLock_*`) parks one model, not the account: such a row is not `cooldown`, and it reads `unavailable`, so it lands in `error`.
- `all`, `active` and `inactive` are unchanged; an unknown value still passes everything through.
