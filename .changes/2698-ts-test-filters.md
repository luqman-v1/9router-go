### feat(tokensaver): add test-coverage, kubectl-logs and hexdump content filters

- `pytest --cov` / `jest|vitest --coverage` tables now collapse covered rows (≥90%) to one counter line while the header, under-threshold rows and TOTAL stay verbatim; `go test -cover` one-liners are kept, and tables under 30 file rows pass through untouched.
- `kubectl logs` gets its own filter: the ERROR/WARN/FATAL/PANIC window is kept verbatim, timestamped INFO/DEBUG request lines are dropped, identical runs collapse, and streams under 100 lines pass through untouched. `kubectl get/describe` behaviour is unchanged.
- `xxd`/`hexdump`/`od` dumps collapse runs of ≥10 identical payload rows (offset column ignored) to the run's first row plus a range marker; the first and last 4 lines of a dump stay verbatim.
- All three are command-known-lane only: a Read of a saved report or dump is never rewritten. New additive filter-rule field `minLines` implements the line floor.
