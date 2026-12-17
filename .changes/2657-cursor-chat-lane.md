### feat(cursor): add the Cursor chat lane

Upstream parity: decolua/9router@0518d09c.

- The Cursor connection rides the AgentService/ChatService Connect RPC (`agent.v1.AgentService/Run`) instead of the bare bearer stub: protobuf codec for agent frames, the `x-cursor-checksum` computation, the `session_rt_` refresh flow with its DPoP JWK, composer thinking unwrapping, and empty-turn tail-only retry for long sessions.
- The bearer-stub path remains as the fail-open fallback when a session cannot be established; Connect-trailer auth failures surface as 401 so account rotation engages.
- Thinking deltas decode as `update.thinkingDelta(4) { delta.text(1) }` per upstream cursor.js:770.
- Proven against httptest fakes only (framing, checksum vectors, refresh, retry, trailer-auth rotation); no live Cursor credentials were exercised.
