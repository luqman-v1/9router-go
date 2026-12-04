### Changed

- Split `internal/handlers/dashboard/usage_providers.go` into same-package files by provider: shared types and HTTP/quota helpers, zed, deepseek/deeprelay/synthetic, groq and commandcode, ollama, qoder and codebuddy, kiro, grokcli, and antigravity. No behavior, provider routing, or response-shape change; all dashboard tests are unchanged.

Refs #1516
