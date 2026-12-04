### Changed

- Split `internal/handlers/chat/fallback.go` into same-package files by responsibility: account fallback orchestration, upstream error and refusal classification, the forward path, forward-path body/protocol detection, token-saver context helpers, and retry/reset hint parsing. No behavior or contract change; all chat tests are unchanged.

Refs #1516
