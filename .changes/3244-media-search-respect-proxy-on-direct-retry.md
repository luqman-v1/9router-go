### fix(media): respect proxy assignment before direct retry in Antigravity and Xquik search
- why: tryAntigravitySearchConn and tryXquikSearchConn retried transport failures through directHTTPClient without checking shouldRetryDirect(connData), leaking credentials from the host IP on proxy-assigned connections
- what: add shouldRetryDirect(connData) to both direct-retry guards and add TestSearchDirectRetry_RespectsProxyAssignment
- how verified: targeted go test ./internal/handlers/media (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
