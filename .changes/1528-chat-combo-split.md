### Changed

- Split `internal/handlers/chat/combo.go` into same-package files by domain: capability detection and ordering, strategy/rotation, the OpenAI-chat fallback loop, the Anthropic-Messages fallback loop, shared fallback helpers, fusion handling, and sticky state lifecycle. Also drop three dead capability helpers (`visionProviders`, `pdfProviders`, `modelHasCapability`) that nothing referenced. No behavior or contract change; chat tests are unchanged and pass.

Refs #1516
