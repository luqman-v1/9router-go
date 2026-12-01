### Changed

- Split `internal/translator/request.go` into same-package files by domain: core Claude→OpenAI request translation, single-message conversion, cache_control preservation/capping/anchoring, inbound Claude body sanitation, Claude Code identity banner handling, argumentless tool calls and inline tool edits, and mid-array system turn lifting. No behavior or wire-contract change; translator tests are unchanged and pass.

Refs #1516
