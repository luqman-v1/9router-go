### Fixed

- Model and deployment ids stay inside one upstream URL segment on Azure OpenAI, Vertex AI and the Gemini native lane (`/`, `?` and `#` percent-encoded; empty, `.` and `..` refused with a request-scoped 422 before dialing). Ordinary ids keep byte-identical URLs, and provider routing, action syntax and query semantics are unchanged. Prior art: agent-router `b5063c45` (`internal/translator/model_path.go`), not decolua parity. Verified with `go test ./internal/proxy/ ./internal/proxy/executor/ ./internal/handlers/chat/ -count=1`, `gofmt` and `go vet`.
