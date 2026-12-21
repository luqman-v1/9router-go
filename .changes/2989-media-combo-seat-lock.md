# Media combo lane now parks failing seats

The media combo lane's upstream-error path only logged and moved on, so a dead
seat (401/429) was selected first again on every request, paying its full
upstream round trip each turn. The combo error branch now runs the same
accounting as the direct lane: classify with
`providers.ClassifyErrorForProvider`, and on `ShouldFallback` lock the
connection for the sub-model via `Repo.LockConnectionModel` with the
classification's cooldown and backoff level. Billable video creation keeps its
5xx no-rotate rule — the break still precedes any lock.
