### refactor(chat): split the Antigravity quota cache from the remote reads and the weekly parser

`internal/handlers/chat/antigravity_quota.go` was 862 LOC. It held the local
cache and blocking state, the remote quota refresh, and the weekly-summary lane,
which share only the two public structs:

| File | LOC | Domain |
|---|---:|---|
| `antigravity_quota.go` | 357 | Local state: `AntigravityModelQuota`, `AntigravityWeeklyQuota`, `antigravityQuotaBaseURL`, the four cache maps/mutexes, `applyActiveStrikeBlocks`, `ClearAntigravityQuotaCache`, `BlockAntigravityModelUntil`, `IsAntigravityModelServed`, `NoteAntigravityModelNotFound`, `sweepAgRosterMissLocked`, `antigravityModelNotServed`, `IsAntigravityModelBlocked`, `quotaEntryExhausted` |
| `antigravity_quota_refresh.go` | 176 | `RefreshAntigravityQuota` — the live [`fetchAvailableModels`] read |
| `antigravity_quota_weekly.go` | 366 | `AntigravityQuotaError` + its const block, `isExplicitQuotaError`, `HandleAntigravityQuotaError`, `ClearAntigravityStrikes`, `ParseWeeklyQuotaSummary`, `FetchAntigravityWeeklyQuota` |

No behavior, cache key, TTL, strike rule, or parse shape changed. Declaration
set 19→19.

**The cache state stays with its readers.** `IsAntigravityModelBlocked` (106
lines) walks the same four maps that `BlockAntigravityModelUntil` writes, and
`applyActiveStrikeBlocks` folds the strike table into them. Moving the state to
a "state" file and the readers elsewhere would mean a reader and its writer can
drift apart in review — the exact class of bug a mutex-guarded map exists to
prevent.

### Lint on the moved code

Two `errcheck` findings the baseline hid: `defer resp.Body.Close()` in the two
remote readers, both fixed to `defer func() { _ = resp.Body.Close() }()`.

Refs #1516
