### Fixed

- Both guardrail policy reads (`ListGuardrailPolicies`,
  `ListGuardrailPoliciesForScope`) compared `enabled = 1`, the SQLite spelling.
  PostgreSQL declares `guardrail_policies.enabled` BOOLEAN and has no
  boolean = integer operator, so on a PostgreSQL install the read failed with
  SQLSTATE 42883 — and the guardrail resolver fails closed on a store error,
  which took the whole request path down with it. The comparison now binds the
  Go `bool` the writes already bind, and each engine stores its own form.
- The dashboard scope list and the resolver chain both see exactly the enabled
  policies on either engine. Writes were already portable; only the two reads
  moved.

Refs #2086

