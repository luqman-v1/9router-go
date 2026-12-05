### refactor(chat): split connection selection from proxy-pool rotation, filters and strategies

`internal/handlers/chat/connections.go` was 1057 LOC after #1857. Four
domains lived in it, and only the first is what the file is named for:

| File | LOC | Domain |
|---|---:|---|
| `connections.go` | 536 | Selection: `CredentialFallbacks`, `errNoUsablePool`, `GetBestConnection`(+`WithContext`, `getBestConnection`), `getBestConnectionWithContext`, `connectionModelBlocked`, `pinnedConnectionIneligible`, `quotaCacheBlocked`, `getSessionAffinity` |
| `connections_pool.go` | 302 | Proxy-pool assignment and rotation: `excludedFrom`, `ResolveProviderProxyPoolID`(+`resolveProviderProxyPoolID`, `...From`), `poolRotationCursors`, `rotatedActiveProxyPool`(+`Within`), `advancePoolCursorPast`, `providerStrategyKeys`, `connRotationStrategy`, `proxyPoolCounterpart`, `applyProviderProxyPool` |
| `connections_filters.go` | 137 | `codexAccountServesModel`, `filterConnectionsByEnabledModels`, `filterExpiredQoderConnections`, `filterConnectionsForServiceKind`, `filterConnectionsForModel`, `canonicalLockModel` |
| `connections_strategy.go` | 149 | `ApplyConnectionStrategy`, `applyConnectionStrategy`, `selectByRecency` |

No behavior, strategy ordering, or pool-rotation rule changed. Declaration set
31→31.

### Why `getBestConnectionWithContext` is not cut

It is 364 lines, and it is **one** selection pass: one loop over the candidate
list with eight pieces of live state (the pinned connection, the excluded set,
the pool binding, the model gate, the quota gate, the sticky counter, the
selected connection and the reason it was chosen). Every earlier attempt at
this shape in the repository threads that state through a signature and loses
the invariant that only one candidate is selected per pass. The four files
above put each *independent* domain next to the code that uses it, which is
what the >500 rule asks for; carving the single pass itself would trade a long
function for a fragile one.

`connections.go` remains at 536 LOC — above the review band and below 600, with
its remaining 1000-line neighbours already split in #1857.

### Lint on the moved code

One `ineffassign`: `oldest = nil` immediately before `break` in `selectByRecency`
was never read. Removed; the loop's behaviour is unchanged because the `break`
leaves the scope the variable lives in.

Refs #1516
