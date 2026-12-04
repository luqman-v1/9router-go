### Changed

- Split `internal/handlers/dashboard/validate.go` into same-package files by probe family: shared probe infrastructure and helpers, the custom-node connection probe, provider dispatch with the generic/anthropic/nous probes, the per-provider API probes, the web-cookie probes (grok-web, perplexity-web), and the Qoder probe. No behavior, endpoint, or message change; all dashboard tests are unchanged.

Refs #1516
