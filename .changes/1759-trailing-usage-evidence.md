### Fixed

- A stored usage row now records where each token counter came from. `logUsage` writes a `usage_evidence` source (`reported` / `estimated` / `unknown`) beside each numeric placeholder in the existing `tokens` JSON column, so the usage page can tell a provider-reported count from a gateway estimate.
- The evidence policy is presence-aware. A real upstream receipt (a nonnil `*translator.OpenAIUsage`) is authoritative: a positive count is `reported`, and an ambiguous value-struct zero is left untouched and `unknown` — never overwritten by a body/response estimate and never claimed `reported`. An absent cache field (a zero) is `unknown`, not `reported` through that zero; a positive cache count is `reported`. Only the no-receipt path (nil usage, as the media handlers pass) keeps the existing behavior of filling a missing counter from the request body or response text and tagging it `estimated`.
- The numeric fields, `total_tokens`, cost and quota settlement are unchanged. `total_tokens` is always derived as `prompt_tokens + completion_tokens` at this layer; `OpenAIUsage` carries no upstream total to preserve.

### Why

- Upstream OmniRoute `main` pin `332e93b95be914b8258ff96f3514ee60b7788c4e` (`open-sse/utils/usageEvidence.ts`) records the same evidence and never overwrites a reported count with an estimate. Go had the estimate path but no evidence, so a guessed counter was indistinguishable from a measured one.
- No schema change: the evidence rides in the existing `tokens` JSON column, so SQLite and PostgreSQL are untouched.

### Verification

- `go test ./internal/handlers/chat/ -run 'TestUsableTokenCounter|TestEstimateUsageEvidence|TestEstimateUsageEvidencePresent|TestUsageEvidenceJSONRoundTrip|TestLogUsagePersistsUsageEvidence'`, `go test -race` on the same set plus the usage-writer tests, `go vet`, `gofmt`.
- `TestLogUsagePersistsUsageEvidence` drives the real `logUsage` path against a temporary SQLite database and reads the stored `usageHistory.tokens` blob back: absent cache is `unknown`, a positive cache count is `reported`, nil usage keeps the existing estimates, and a nonnil ambiguous zero is neither overwritten nor claimed `reported`. These assertions are red on the prior commit (absent cache read as `reported` through a zero; a nonnil zero overwritten by an estimate).

### Scope

- This change records evidence on the row `logUsage` writes. It does not add a trailing-usage cumulative-receipt merge: the gateway's production usage path accumulates a typed `*translator.OpenAIUsage` (via `ParseResponseUsage` / `AccumulateClaudeStreamUsage`) and has no map-based cumulative-receipt merge to repair, so the `repairTrailingInput` / `resolveTrailingUsageSummary` prior art from OmniRoute `passthroughTrailingUsage.ts` has no production caller here and is not ported. That cumulative-receipt merge remains outstanding and is not claimed closed by this change.
