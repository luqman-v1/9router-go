### Fixed

- A stored usage row now records where each token counter came from. `logUsage` tags the counters it estimated from the request body or response text with a `usage_evidence` source (`reported` / `estimated` / `unknown`) beside the numeric placeholder, so the usage page can tell a provider-reported count from a gateway estimate. The numeric fields are unchanged: the evidence travels beside them, and a counter the upstream reported — including an explicit zero — is never replaced by an estimate.

### Why

- Upstream OmniRoute `main` pin `332e93b95be914b8258ff96f3514ee60b7788c4e` (`open-sse/utils/usageEvidence.ts`) records the same evidence and never overwrites a reported count with an estimate. Go had the estimate path but no evidence, so a guessed counter was indistinguishable from a measured one.
- No schema change: the evidence rides in the existing `tokens` JSON column, so SQLite and PostgreSQL are untouched.

### Verification

- `go test ./internal/handlers/chat/ -run 'TestUsableTokenCounter|TestEstimateUsageEvidence|TestUsageEvidenceJSONRoundTrip|TestLogUsagePersistsUsageEvidence'`, `go test -race` on the same set plus the usage-writer tests, `go vet`, `gofmt`.
- `TestLogUsagePersistsUsageEvidence` drives the real `logUsage` path against a temporary SQLite database and reads the stored `usageHistory.tokens` blob back: a reported count stays reported, a missing count is stored `estimated`, and an absent counter with no body or response stays `unknown`.

### Scope

- This change records evidence on the row `logUsage` writes. It does not add a trailing-usage receipt merge: the gateway's production usage path accumulates a typed `*translator.OpenAIUsage` (via `ParseResponseUsage` / `AccumulateClaudeStreamUsage`) and has no map-based cumulative-receipt merge to repair, so the `repairTrailingInput` / `resolveTrailingUsageSummary` prior art from OmniRoute `passthroughTrailingUsage.ts` has no production caller here and is not ported.
