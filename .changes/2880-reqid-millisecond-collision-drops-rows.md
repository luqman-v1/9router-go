### fix(usage): make the request id collision-proof under concurrent turns

- Append 8 crypto/rand hex characters to the usage request id (`UnixMilli-model` → `UnixMilli-model-<rand8>`): two concurrent turns to one model in the same millisecond produced the same id, and the `requestDetails` insert (`ON CONFLICT(id) DO NOTHING`) silently dropped the loser's row — the normal agent-loop pattern lost a detail row per collision.
- The same id keys the compression-analytics `RequestID`, which gains uniqueness on every request.
- Add `TestUsageRequestIDUniqueUnderParallelTurns`: 8 parallel `LogUsage` calls to one model must leave 8 `requestDetails` rows (before the fix, same-millisecond collisions left 2 of 8).
