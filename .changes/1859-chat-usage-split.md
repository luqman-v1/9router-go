### refactor(chat): split usage logging by responsibility

`internal/handlers/chat/usage.go` was 1120 LOC carrying three concerns that
only share the `ChatHandler` receiver. Split along them:

- `usage.go` (341) — the entry points: `LogUsage`/`logUsage` orchestration,
  cache-creation split helpers, and `shouldLogRequestDetail`.
- `usage_daily.go` (416) — the daily-usage ledger: the memoised
  read/write-for-update pair, `upsertDailyUsage`, `upsertDailyUsageError`,
  the JSON accessors, `maskAPIKey`, and `resolveCompressionMode`.
- `usage_detail.go` (418) — request-detail capture: `LogFailure`,
  `sanitizeDetailError`, `truncateDetailText`, and the message/content/image
  extractors that build the preview.

No behavior, signature, or persisted-JSON change. Declaration set 31→31; the
non-blank line multiset differs only by the extra `package`/`import` headers.

Verified: `go build`, `golangci-lint --new-from-rev` (0 issues), and
`go test ./internal/handlers/chat/`.

Refs #1516
