### fix(resilience): preserve existing gate maxConcurrency when Block is called
- why: Block called gateFor(key, defaultMaxConcurrency), which unconditionally overwrote maxConcurrency on existing gates and allowed extra queued waiters to wake early on MaxConcurrency=1 accounts
- what: add gateForBlock(key) that leaves existing gate maxConcurrency untouched and only applies defaultMaxConcurrency when creating a new gate; add TestBlockPreservesExistingMaxConcurrency
- how verified: go test -count=1 ./internal/resilience/... (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
