### feat(auth): surface login lockouts with per-IP unlock

- The Security panel lists live per-IP login lockouts (IP, fails, lock level, locked until, last fail — newest first, capped at 100) and can clear one IP's lockout without touching the others (`POST /api/security/lockouts` with `{"action":"unlock","ip"}`).
- The unlock is audited through the dashboard audit middleware and sits under the always-protected gate: an engine client API key can never lift a login lockout.
