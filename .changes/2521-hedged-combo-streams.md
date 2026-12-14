# <PR> — feat(combo): delayed-hedge racing for streaming combos

Source: 9router-pro v0.5.109-pro.19 (opt82) — a Pro operator default, NOT
upstream (decolua/9router) parity. Pro's `COMBO_HEDGE_DELAY_MS` (15s,
`open-sse/config/runtimeConfig.js`) is raced by `open-sse/services/comboHedge.js`;
this ports the behaviour natively, with no UI port.

- A streaming combo member that has produced no response bytes within the hedge
  window now races the next member in parallel. The first byte wins; the
  loser's upstream request is cancelled through its own context (closing its
  connection) and every later byte it writes is dropped, so exactly one
  member's stream reaches the client.
- The loser carries its own budget, started when it starts, so the hedge
  window is spent waiting rather than generating, and an all-stall turn still
  ends with a bounded 504 instead of hanging until the client gives up.
- The raced member is consumed: the combo loop skips it instead of re-sending
  the same request, and a turn runs at most one hedge.
- A hedged winner ends the turn before any failure bookkeeping runs, so a
  loser that never served a byte cools neither its account nor its model.
- A custom JSON node is a business call whose operation may not be repeated,
  so it never races: the hedge is cancelled before it can send anything.
- Arming mirrors Pro's condition — streaming, a next member exists, and the
  window fits inside the member's first-response budget. Non-streaming
  combos, single-member combos, and combos with no first-token budget keep
  today's behaviour.