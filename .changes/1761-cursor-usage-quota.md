### feat(usage): read Cursor IDE quota from the DashboardService

Upstream decolua/9router@3ef4d8e3 parity (#4689): a Cursor connection now has
a live quota reader on its provider card.

- `GetCurrentPeriodUsage` (Connect JSON POST on api2.cursor.sh) carries the
  plan spend buckets: `Plan (USD)` in 2-decimal USD from cents,
  `Included usage` when no limit is published, `Auto models (%)` and
  `Named models (%)`, `On-demand (USD)` for an individual spend limit and
  `Team on-demand (USD)` for a pooled one, with the cycle end as resetAt.
- Enterprise plans report nothing on the period payload; they fall back to
  the `/auth/usage` request buckets, which become `<key> requests` rows.
- The request identity mirrors the IDE: the stored `method::` prefix is
  stripped from the token, the machine id is the connection's own or its
  sha256 derivation, the session id is uuidv5 over the token, and
  `x-cursor-checksum` is the IDE's Jyh cipher over the machine id.
- 401/403 answer the reconnect message; an empty payload falls back to
  `/auth/usage` and then to the provider's `displayMessage`; the plan label
  is a best-effort `GetPlanInfo` read that fails open.

The Jyh-cipher checksum is pinned against an independent transcription of the
upstream algorithm for five fixed minute-stamp/machine-id pairs, and the new
tests fail to compile on base (`undefined: cursorChecksumAt`).
