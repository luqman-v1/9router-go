### feat(routing): usage-based routing strategy for combo members

- LiteLLM's `usage-based-routing` adapted to a gateway with no per-member TPM/RPM limits (#2714): a new `usage-based` combo strategy orders members by measured consumption from the `usageHistory` ledger — least tokens first, cost as the tiebreak — instead of by how often each was scheduled to lead (`least-used`).
- One windowed read: a `GROUP BY` per `(provider, model)` over a rolling 1-hour window, answered through `idx_uh_ts`; members resolve to the ledger's spellings through the existing alias/node-prefix helpers. Zero-usage members keep the stored order first, and the failure path is untouched — the strategy only reorders the chain the fallback loop walks.
- Accepted wherever strategy strings are accepted today (global combo routing mode, per-combo override, dashboard combo card); no new setting, no Redis, no schema change. A ranking read that errors falls back to the stored order.
