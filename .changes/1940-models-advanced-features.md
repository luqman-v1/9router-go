### Changed

- **Models moves into Advanced Features.** The Models entry leaves the General group's top run and joins Advanced Features beside Playground and Token Saver, so General stays the six everyday surfaces (Endpoint & Key, Providers, Combo & Vision Adapter, Usage, Quota Tracker, CLI Tools). The entry id is unchanged, so a saved sidebar order or visibility list keeps the row wherever the operator stored it.

### Verification

- `cd web && bun test src/lib/nav.test.ts` — 30 pass, 0 fail (190 expect() calls), including the arrangement model against the new declaration order.
- `cd web && bun run build` — real SPA build passes; `go vet ./...` clean (no Go files changed).
- Before/after screenshots in `docs/pr1940-screenshots/`: Models under General on merged `main` (fdac77d3), under Advanced Features on this branch.
