### Fixed

- A stored usage row now records where each token counter came from. `logUsage` tags the counters it estimated from the request body or response text with a `usage_evidence` source (`reported` / `estimated` / `unknown`) beside the numeric placeholder, so the usage page can tell a provider-reported count from a gateway estimate. The numeric fields are unchanged: the evidence travels beside them, never in place of them.
- A trailing output-only receipt no longer risks having a reported total rewritten. The trailing-usage repair fills a missing input count from the request-body estimate and tags it `estimated`, but leaves a reported `total_tokens` alone, because a reported total may include categories the estimate does not know about. An explicit zero stays reported and is never replaced by an estimate, and an output-only cumulative receipt keeps the prior reported input count instead of erasing it.

### Why

- Upstream OmniRoute `main` pin `332e93b95be914b8258ff96f3514ee60b7788c4e` (`open-sse/utils/passthroughTrailingUsage.ts`, `open-sse/utils/usageEvidence.ts`) records the same evidence and never overwrites a reported total with an estimate. Go had the estimate path but no evidence, so a guessed counter was indistinguishable from a measured one.
- No schema change: the evidence rides in the existing `tokens` JSON column, so SQLite and PostgreSQL are untouched.

### Verification

- `go test ./internal/handlers/chat/ -run 'TestUsableTokenCounter|TestDeriveUsageEvidence|TestRepairTrailingInput|TestResolveTrailingUsageSummary|TestUsageEvidenceJSONRoundTrip|TestEstimateUsageEvidence'`, `go test -race` on the same set plus the usage-writer tests, `go vet`, `gofmt`.
- New `internal/handlers/chat/usage_trailing_test.go` drives the repair and merge paths with synthetic receipts: a reported zero stays reported, a missing prompt count is repaired and tagged estimated, a reported total is not rewritten, and an output-only receipt keeps the prior input count.