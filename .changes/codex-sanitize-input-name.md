### fix(executor): sanitize invalid Responses input[].name for Codex
- why: Codex rejects Responses requests with HTTP 400 when `input[N].name` contains characters outside `^[a-zA-Z0-9_.-]+$` (for example, MCP tool names containing `:` or spaces)
- what: normalize invalid character runs in `input[].name` to `_` inside `stripCodexUnsupportedTokenParams` while leaving valid names untouched
- how verified: `go test ./internal/proxy/executor/...` and `scripts/sanitation-check.sh`
