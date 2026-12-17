### feat(tokensaver): add the build-go, build-cpp and build-ninja content filters

- `go build`/`go vet`/`go mod` output now collapses walls of `go: downloading` lines into one counter line (last module visible), keeping compiler diagnostics and `# package` headers verbatim (#2666).
- gcc/clang bodies with ≥20 warning lines fold repeated warning signatures into one `... (warning ×N: <signature>)` counter per signature; first occurrences, errors, linker errors and the compiler summary stay verbatim (#2667).
- ninja/`cmake --build` progress floods (>20 consecutive `[N/M]` lines) collapse to the run's first line, a `... (progress: A → B of M steps)` counter, and the last line; `FAILED:` blocks and error diagnostics stay in position (#2668).
- Each filter is command-gated (`CompressTextWithCommand` lane only), honors the existing per-filter RTK toggles, and passes through bodies under its thresholds or the 30% min-save guard untouched.
