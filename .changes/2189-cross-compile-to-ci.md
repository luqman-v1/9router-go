### chore(agents): cross-platform compilation moves to CI

Local development compiled for the host OS only from now on; the
cross-platform compile is CI's job, and CI already does it on every PR.

The cost that decided it, measured on the reference dev box (4 vCPU, 11 GB
RAM, go1.27.4, `CGO_ENABLED=0`, `GOAMD64=v1`):

- `make cross` — 8 binaries over 6 targets — took **18m06s** from a cold
  build cache and 42s warm.
- One target (`GOOS=windows GOARCH=amd64 go build ./cmd/9router-go/`) took
  98s cold, 0.5s warm. `go build ./...` for one foreign target: 186s cold.
- The cause is the dependency closure, not the binary: `cmd/9router-go` pulls
  **692 packages** and Go's build cache is keyed per target, so every distinct
  `GOOS/GOARCH` recompiles all of them. PGO makes it worse — a cold build
  took 233s with `default.pgo` and 89s with `-pgo=off`, and the
  PGO-instrumented artifacts are not reusable by a non-PGO build.
- Unbounded `make -j` was the worst of the three: seven `go build`
  invocations, each spawning up to four compiler processes, thrashed 4 cores
  and 11 GB and took 18m06s, while `-j4` took 14m20s.

**What changed:**

- **AGENTS.md §4.I (new)** states the policy: `make build` + `go test ./...` +
  `make vet-svelte` locally; cross-platform compilation is CI's job. §4.F's
  portability condition now compiles the **whole module**
  (`go build -o /dev/null ./...`) rather than only `./cmd/9router-go/`,
  because the guarantee is per package — `cmd/9router-tray`, `internal/tray`,
  `internal/dbtest` and `tools/sitegen` are not reachable from the release
  binary, so the old loop never compiled them for a foreign target.
- **`make cross-check`** is the copy-runnable form of that loop, and the
  `cross` CI job now runs it on every PR, right after `make cross`.
- **`make cross` is bounded to `-j4`** (`CROSS_JOBS`, overridable), which is
  21% faster than the unbounded form on a 4-core box.

Nothing was lost by moving the work: the `cross` job runs the same
`make cross` the release runs, asserts each artifact's architecture with
`file`, verifies `SHA256SUMS.txt`, and now additionally compiles every package
for every target. That is a strictly larger gate than the old local loop —
only the location of the minutes changed.
