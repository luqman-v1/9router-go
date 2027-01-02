### fix(oauth): validate numeric app_port in Codex and ChatGPT loopback proxies
- why: HandleCodexStartProxy and HandleChatGptStartProxy accepted arbitrary non-numeric app_port values and redirectToDashboard interpolated them directly into the Location header, allowing open redirects like http://localhost:@evil.example/callback
- what: add validLoopbackPort requiring canonical TCP port 1..65535 and enforce it in both start handlers and redirectToDashboard; add codex_proxy_port_test.go
- how verified: go test -count=1 ./internal/handlers/oauth/... (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
