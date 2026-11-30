### ⚡ Three per-request SQLite costs removed from the `/v1` hot path

- API-key usage accounting no longer writes to SQLite on every authenticated
  request: `RecordApiKeyUsage` coalesces `usedCount`/`lastUsedAt` in memory and
  flushes at most once per 5s (synchronously on key delete/deactivate and on
  shutdown). Flush failures stay best-effort and only accepted keys are counted.
- The request settings holder #1590 installed at the chat entry points now
  covers the middleware chain too: the inbound guardrail kill-switch and the
  rate-limit fallback read the row through the same holder, so one request pays
  one settings-row read instead of three.
- Guardrail policy resolution is memoized per request per target, so a failover
  chain resolves the policy once instead of once per attempt.

Measured with a counting driver on the real middleware chain: three requests
dropped from 6 settings-row reads + 3 `UPDATE apiKeys` to 3 reads + 0 writes.