### feat(usage): provider-with-most-keys summary for the usage API

- `GET /api/usage/providers` now carries an additive `mostKeysProvider` aggregate beside the existing `providers` list: the provider holding the most active keys, with the count (`{"provider":"openai","activeKeys":3}`).
- Backward compatible and additive: the `providers` list is byte-identical, hidden providers never win the aggregate, ties break to the first listed provider so the answer is deterministic, and an install with no active keys omits the field entirely — the response is then exactly what this endpoint returned before.
- No UI in this change; the dashboard card that reads the field is separate work.
- Ported from 9router-pro v0.5.109-pro.19 (opt83) as operator behavior, not upstream parity.