### Fixed

- **NVIDIA `z-ai/glm-5.2` context window (200k → 1M).** The exact `"nvidia"` row in `internal/providers/capabilities.go` still declared `ContextWindow: 200000`, and an exact provider row outranks the `*glm-5.2*` pattern (`1000000`) in the capability resolution order. `GetCapabilitiesDetailForModel("nvidia", "z-ai/glm-5.2")` therefore reported 200000/128000 while the `tokenrouter` and `freebuff` lanes serving the same model id resolved 1M from the pattern — one model, three lanes, two different windows. The row now reads `ContextWindow: 1000000`; `MaxOutput: 128000`, `Reasoning: true` and `ThinkingFormat: "openai"` are unchanged, and `thinking_levels.json` is untouched because thinking resolution stays on the upstream-synced path.

  Parity source: upstream `decolua/9router#4544`, merged as `0f7f6e72a9a63678e2d7801be0cd907fc67df739` (on `master`) — a `decolua/9router` parity port, not a Pro or OmniRoute feature.

  Verified red-then-green: the new `TestCatalogSweepNoFloorWhereSourceExists` rows for `nvidia`/`tokenrouter`/`freebuff` × `z-ai/glm-5.2` failed with `contextWindow = 200000, want 1000000 (maxOutput=128000)` before the change and pass after it; `gofmt -l internal/providers/` is empty, `go vet ./internal/providers/...` is clean, and `go test -count=1 ./internal/providers/...` reports `ok 9router/proxy/internal/providers` (AGENTS.md §3.E sweep).
