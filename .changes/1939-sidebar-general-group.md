### Added

- **Sidebar regrouped under a collapsible `General` group.** The top of the sidebar is now a labelled, foldable `General` group (Endpoint & Key, Providers, Models, Combo & Vision Adapter, Usage, Quota Tracker, CLI Tools) instead of an unlabelled run of nine entries, and Playground and Token Saver move into Advanced Features, the one group for everything beyond the everyday surfaces. Saved sidebar order and visibility lists keep working unchanged: group ids are not stored in the arrangement, and the entry ids did not change.

### Fixed

- **A labelled sidebar group folds even while it holds the active tab.** The group holding the active tab used to force itself open, so clicking its header did nothing exactly where the operator was working. The fold now applies and the folded group keeps the active row visible, so the page the operator is on never disappears under a fold.

### Verification

- `cd web && bun test src/lib/nav.test.ts` — 30 pass, 0 fail (190 expect() calls), including the arrangement model against the new grouping.
- `cd web && bunx svelte-check --threshold error` — 0 errors, 5 pre-existing warnings.
- `cd web && bun run build` — real SPA build passes; `go vet ./...` clean; `go test -count=1 ./...` green except the known environmental `TestCheckPortReportsNonHealthAnswerAsForeign` (a live gateway daemon holds :20130 on the capture host), reproduced byte-identically on a pristine `origin/main` worktree.
- Before/after screenshots in `docs/pr1939-screenshots/`: the new General group, and the fold fix — click no-op on System while Settings is active on `main`, versus General folding with Endpoint & Key still drawn and highlighted on this branch.
