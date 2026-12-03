### Performance

- **The model pricing matcher walks the pattern in place instead of splitting and lowering it** (Closes #1807): `matchPricingPattern` runs twice per request and paid `strings.Split` plus a `strings.ToLower` per segment — 3–4 allocations per call, ~4MB of the request path in the measured rig (`strings.genSplit` 2.37%, out of the top 300 after this change).
- Because a rewritten matcher is only safe if provably identical: `TestMatchPricingPatternAgreesWithTheSplitVersion` runs the previous implementation and the new one over 22 patterns × 17 model ids (multi-star, empty segments, leading/trailing stars, bare `*`, mixed case) and fails on any disagreement; `TestMatchPricingPatternDoesNotAllocate` pins 0 allocations for wildcard pairs.
- No behaviour change: the existing parity table and the whole `internal/pricing` suite pass unchanged; `go vet` and `gofmt -s` clean.
