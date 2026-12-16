### fix(catalog): retire Claude Fable 5.1 from the GitHub Copilot and OpenCode Zen catalogs

Upstream parity: decolua/9router@12e7930e.

- Fable 5.2 replaces 5.1 as the flagship, so upstream stopped advertising 5.1 in the claude, GitHub Copilot and OpenCode Zen catalogs while keeping the capability and pricing rows so an existing config still translates and bills $10/$50.
- This fork's Go catalogs had already dropped the id, but the dashboard still listed it in the `gh`, `ocz` and `commandcode-goat` blocks, the Go commandcode catalog still carried it, and the thinking-levels fixture (test map + testdata json) mirrored the stale rows — all now match upstream.
- The sumopod lane keeps serving the model: that gateway's own live `/v1/models` catalog still lists it, so the row stays everywhere and the new test pins it in both directions.
- Verified red on base (six assertions: commandcode catalog, three dashboard blocks, two fixture lanes) and green on branch; `bun test src/lib/models` 36 pass; golangci-lint 0 issues.
