### fix(guardrails): report every outbound finding, not only rewrites and blocks

- Buffered `ApplyBuffered` now reports any decision with findings, so `log_only` and `warn` leave an audit trail while still changing nothing.
- Streamed `Outbound.writeFrames` reports every window that found something, not only frames it rewrote.
- `ApplyOutbound` now reports through `Policy.AuditDecision`, so outbound audit rows carry the resolved key and model target.
- Tests pin buffered and streamed reporting for every action, no reporting for clean traffic, unchanged stream bytes for `log_only`, and the policy target on `ApplyOutbound`.