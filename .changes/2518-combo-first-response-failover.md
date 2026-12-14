### ✨ Combo first-response failover

- A streaming combo member that sends no response within 60s is now abandoned for the next member, instead of holding the turn until the transport's two-minute header timeout failed it as a generic 502.
- Source: 9router-pro pro.19 (opt78) — operator/routing behaviour, not an upstream-parity port.
- The window is disarmed by the first byte, so a stream that has begun is never cut and an answer is never double-billed; single-member combos, the last sendable member and non-streaming requests keep the global deadline.
- Operators who set a combo's `firstTokenTimeoutMs` keep their own value; the 60s bound only fills the gap when that setting is off.