### feat(guardrails): add trigger statistics aggregation

Pro-sourced (giienew/9router-pro `src/app/api/prompt-injection/stats/route.js`): a read-only aggregate over `guardrail_logs` so an operator can see which guardrail policy is actually firing.

- New endpoint `GET /api/guardrails/stats?days=N` → `{days, totals}`, one total per detector over the window. `days` defaults to 14, clamps to 1–90, and the clamp doubles as the 90-day retention: older rows are never read.
- Read-only — the endpoint never writes; rows keep flowing from the request path that records guardrail decisions. The raw log listing is unchanged.
- The Security panel's audit log shows the totals per detector with the window length.
