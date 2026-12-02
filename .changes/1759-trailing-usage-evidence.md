### Fixed

- A stored usage row now records where each token counter came from. `logUsage` writes a `usage_evidence` source (`reported` / `estimated` / `unknown`) beside each numeric placeholder in the existing `tokens` JSON column, so the usage page can tell a provider-reported count from a gateway estimate.
- The evidence tags are presence-aware without changing any number. A counter the gateway filled from the request body or response text is `estimated`; a positive counter the upstream reported is `reported`; a zero the gateway did not fill is `unknown`. An absent cache field (a zero) is `unknown`, not `reported` through that zero; a positive cache count is `reported`.
- The numeric estimation, `total_tokens`, cost, TPM settlement and daily aggregates are byte-for-byte the legacy behavior: the fill conditions and values are unchanged, so a typed receipt that omits a field still gets the same per-counter fallback the cost and quota paths already used.

### Why

- Upstream OmniRoute `main` pin `332e93b95be914b8258ff96f3514ee60b7788c4e` (`open-sse/utils/usageEvidence.ts`) records the same evidence. Go had the estimate path but no evidence, so a guessed counter was indistinguishable from a measured one.
- No schema change: the evidence rides in the existing `tokens` JSON column, so SQLite and PostgreSQL are untouched.

### Verification

- `go test ./internal/handlers/chat/ -run 'TestUsableTokenCounter|TestEstimateUsageEvidence|TestUsageEvidenceJSONRoundTrip|TestLogUsagePersistsUsageEvidence'`, `go test -race` on the same set plus the usage-writer tests, `go vet`, `gofmt`.
- `TestLogUsagePersistsUsageEvidence` drives the real `logUsage` path against a temporary SQLite database and reads the stored `usageHistory.tokens` blob back for empty, partial and positive typed receipts: absent cache is `unknown`, a positive cache count is `reported`, a filled counter is `estimated`, an unfilled zero is `unknown`, and the numeric prompt/completion/total match the legacy estimate. The cache and unfilled-zero assertions are red on the prior commit (absent cache read as `reported` through a zero).

### Scope

- This change records evidence on the row `logUsage` writes. It does not add a trailing-usage cumulative-receipt merge: the gateway's production usage path accumulates a typed `*translator.OpenAIUsage` (via `ParseResponseUsage` / `AccumulateClaudeStreamUsage`) and has no map-based cumulative-receipt merge to repair, so the `repairTrailingInput` / `resolveTrailingUsageSummary` prior art from OmniRoute `passthroughTrailingUsage.ts` has no production caller here and is not ported.
- A typed `int` zero cannot be distinguished from an omitted field, so the original explicit-zero-preservation and cumulative-receipt requirements remain open and are not claimed closed by this change.
