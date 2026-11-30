### Fixed

- Two changelog fragments on `main` were byte-identical copies of another fragment, so the dashboard's changelog modal and the next release notes rendered the same entry twice:
  - `.changes/0000-promptestimate-mutex.md` was a copy of `.changes/1669-promptestimate-mutex.md` (both added by `8966d653`, PR #1669).
  - `.changes/draft-safe-cleanup.md` was a copy of `.changes/1680-tokensaver-safe-cleanup.md` (both added by `a9b18723`, PR #1680).
- The copy whose name carries no PR number also sorted to the TOP of the changelog: `internal/changelogfrag` orders fragments by the leading digit run (`naturalLess`), and a name that starts with a letter has no digit run to compare, so it lands above every numbered fragment. The duplicate the reader saw first was therefore the one that should not have existed.
- Both files are removed; the correctly numbered fragments (1669, 1680) are untouched and still carry the entries.
- `internal/changelogfrag/fragments_test.go` gains `TestRepoFragmentsAreNotDuplicated`, which reads the repository's own `.changes/` directory and fails when two fragments carry the same entry. It was verified by mutation: restoring either duplicate makes it fail with the offending pair named, and the tree is green again once the duplicates are gone.

### Verification

- `go test ./internal/changelogfrag/ -count=1` — pass.
- `go vet ./internal/changelogfrag/` — clean; `gofmt -l internal/changelogfrag/` — empty.
- The assembled changelog was read through the product's own assembler (`go run ./cmd/changelog-merge --tag <probe> --dry-run`): the "Safe deterministic cleanup token saver" and "`promptEstimateFor` now takes `statesMu`" entries each appeared twice before this change and once after it.
