### Guardrails: reversible masking

- Masking is now two-way: when a provider echoes back a value the agent itself sent (and the inbound tap masked), the reply reaches the agent with the original value restored instead of a second `[REDACTED]`.
- Values the provider produced on its own stay masked — the restore set only holds what the agent already held, so nothing new leaks.
- `Decision.Masked` records the original values the mask replaced; the inbound middleware carries the restore set on the request context and the outbound tap (`ScanResponseBody`, `ScanJSONAllow`, streaming window scan) substitutes the span's own text for its redaction.
