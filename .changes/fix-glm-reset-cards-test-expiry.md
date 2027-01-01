### test(dashboard): use dynamic future expireTime in GLM reset card tests
- why: `usage_glm_reset_test.go` hardcoded `"2026-12-31 23:59:59"` (parsed as UTC+8 / Asia/Shanghai), so the fixture expired on 2026-12-31 and caused `TestHandleGetGLMResetCards_Success` to panic (`index out of range [1] with length 1`) and `TestParseGLMResetCardsResponse*` to fail on `main`
- what: add `futureBeijingTime` and `futureRFC3339Time` helpers and replace hardcoded future `expireTime` fixtures in GLM reset card tests (keeping deterministic parser tests in `TestParseGLMResetExpireTime` unchanged)
- how verified: `go test ./internal/handlers/dashboard/...` and `./scripts/sanitation-check.sh`
