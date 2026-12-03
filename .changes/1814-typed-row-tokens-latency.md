### Performance

- **The row's `latency` and `tokens` objects are structs, not maps built per request** (Closes #1813): the map pair measured 768 B/op and 11 allocs against 400 B/op and 3 allocs for the structs (−48% bytes, −73% allocs, −57% time), on every logged request. This was the last map pair left in the row.
- **json/v2 landmine, pinned by test:** `omitempty` does not drop a zero int — the member is kept, unlike encoding/json v1 — so the row's six optional token keys carry `omitzero`. `TestRequestDetailTokensKeepsTheStoredShape` asserts the five base keys are always present at zero, all eleven keys in the full shape, and that the two differ, so swapping the tag back fails the test rather than filling every stored row with zero-valued optional keys.
- `TestRequestDetailLatencyKeepsTheStoredShape` pins the latency object. The failure path's tokens map is untouched (failures are not hot).
- No behaviour change: the existing row key-set, secret-gate, compaction, truncation and masking suites pass unchanged, and the whole `internal/handlers/chat` package is green.
- Member order inside the two objects moves from json/v2's sorted map order to struct declaration order; no consumer reads it, and the members and their presence are identical.
