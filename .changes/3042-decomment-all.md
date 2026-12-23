### Repo-wide comment sweep: restating comments removed, contracts kept

- go/parser-based sweep over all non-testdata Go files: ~29.3K restating/narration comment lines removed across 1,853 files, code bytes untouched (AST-position removal).
- Keep-list: license/SPDX headers, upstream provenance, build/lint directives (go:build, go:embed, nolint), exported-symbol docs, and trailing same-line comments (positionally bound to their statement — dropping one silently removes a lint suppression or field doc).
- The printer drops pre-package comment blocks, so build tags are restored mechanically on the 206 conditional-compilation files; go build ./... proves every platform guard intact.
- Fixes a latent CI gate bug while here: the changelog-fragment check's grep -q SIGPIPEs its producer under set -o pipefail once the changed-file list exceeds the pipe buffer, false-failing any large PR that carries a valid fragment; switched to a SIGPIPE-safe grep -c count.
