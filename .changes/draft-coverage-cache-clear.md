### fix(ci): clear the build cache before the coverage run

The Coverage job failed at the link step with `link: fingerprint mismatch:
9router/proxy/internal/daemon has X, import from 9router/proxy/cmd/9router-go
expecting Y`. A restored Actions build cache held a stale package artifact, and
because a failed run never re-saves the cache, the entry stayed poisoned and
every later run — including main's tip — failed identically. A rerun cannot
clear it.

The job now runs `go clean -cache` before the coverage command: the module
cache survives (no re-download), the packages rebuild cold, and the link is
deterministic. Verified: the exact job command with a fresh build cache links
`cmd/9router-go` under `-covermode=atomic` with no fingerprint error; main's
tip reproduces the failure with the warm cache.