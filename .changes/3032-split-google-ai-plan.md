### Split the oversized google_ai_plan executor (file-split refactor, #1516)

- `internal/proxy/executor/google_ai_plan.go` had grown to 1457 lines, past the 500-line guideline in issue #1516. The Interactions response fold — the gaip event/fold/SSE-reader/stream-source machinery — moves verbatim to `google_ai_plan_fold.go`; the request conversion and `ForwardGoogleAiPlan` stay in `google_ai_plan.go` (now 558 lines).
- Same package, zero signature changes, zero behaviour change: existing tests pass unmodified, and the split is a pure code motion.
