### Added
- Qoder CN prompt anti-queue rewrites ported from `magpie-community/plugins` `main`: `qoderNeutralKimi` (commit `39bc3afe5`, qoder 0.2.81) rewrites a line-start Kimi Code identity opener to a neutral coding-agent line so Qoder CN stops parking the request in the never-moving 10605 / p2 / RESOURCE_LIMIT queue; `qoderNameAlone` (commit `577aedc9d`, qoder 0.2.79) splits a capitalized agent name written before a comma into two sentences (`You are ZCode, an interactive agent` -> `You are ZCode. You are an interactive agent`), leaving Qoder/Lingma/QwenWork, lowercase forms, and non-descriptor clauses unchanged. Composition is `nameAlone(harnessComma(asAgentSDK(neutralKimi(given))))`; user messages are never rewritten.
- Qoder silent first-event watchdog (commit `9e507465e`, qoder 0.2.76): each attempt runs in a child context with a `time.AfterFunc`; a call that sends headers (or nothing) and then no first SSE event within `qoderSilentTimeout` (120s default, package-level test seam) has its body closed, the attempt cancelled, and a 504 `UpstreamError` returned. The timer is stopped as soon as the first frame is read, so a normal long stream after its first event is never killed.

### Verification
- `go test -count=1 -race ./internal/proxy/executor/... -run TestQoder` — pass.
- `go test -count=1 ./internal/proxy/executor/...` — pass.
- `go vet ./...` — clean.
- New tests cover each rewrite, the pipeline order, untouched user messages, and the watchdog (headers hang -> 504, silent body closed -> 504, first frame within timeout then a >timeout pause -> success).