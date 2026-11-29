### perf(dashboard): precompile the free-tier regex in the grok usage parsers (Closes #1630)

- `subAccessOf` and `parseGrokCliBilling` each ran `regexp.MustCompile("^(?i)(free|none|null)$")` inside the function body, recompiling the identical pattern per billing record. Measured at base `c67da579`: 15,364 ns/op, 7,584 B/op, 92 allocs/op per call.
- The pattern moves to a package var `freeTierRe` next to the file's existing compiled `groqDurationRe`, and both call sites use it. After: **86.9 ns/op, 0 B/op, 0 allocs/op — ~177× faster, zero allocations**. Behavior is byte-identical: same pattern, same `(?i)` flag, same MatchString call.
- `TestSubAccessTierClassification` pins the classifier semantics (paid tiers true; free/none/null/false and the empty tier false, case-insensitivity included); `TestSubAccessTierCheckAllocationBound` is the fails-on-base proof — `testing.AllocsPerRun` with a ≤2 bound fails on base at 92.0 allocs/op and passes on this branch. The benchmark is committed alongside.
- Full `go test ./internal/handlers/dashboard/` green.
