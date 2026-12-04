### refactor(providers): split the capabilities resolver from its data tables

`internal/providers/capabilities.go` was 2047 LOC mixing resolution logic
with three large static tables and two unrelated subsystems. Split along the
seams the file already had:

- `capabilities.go` (713) — types (`Capabilities`, `ThinkingRange`,
  `CapabilitiesDetail`, `ComboCapabilities`), the lookup chain
  (`GetCapabilitiesForModel`, `GetCapabilitiesDetailForModel`,
  `GetModelTokenLimits`, the `lookup*` helpers, `mergeCapabilities`), and
  combo aggregation.
- `caps_tables.go` (945) — the static data: `DefaultCapabilities`,
  `modelCapabilities`, `providerCapabilities`, `providerTokenLimits`, the
  Codex/Qoder/Devin blocks, and the `init()` that fills the per-provider
  tables.
- `caps_pattern.go` (251) — `patternCapability`, the 202-line
  `patternCapabilities` table, `initPatternIndex`, `fragsMatch`,
  `matchPattern`.
- `caps_custom.go` (169) — the capabilities cache, the custom-caps CRUD
  (`SetCustomModelCaps`, `GetCustomModelCaps`, `ClearCustomModelCaps`,
  `staticCatalogOwnsModel`), and jailbreak-model detection.

No behavior or signature change. Declaration set 41→41; the non-blank line
multiset differs only by the extra `package`/`import` headers. This file is
the one AGENTS.md §3.E pins the catalog sweep against, and that sweep runs
unchanged: `go test ./internal/providers/` passes.

Refs #1516
