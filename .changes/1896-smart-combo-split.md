### refactor(combos): split the smart-combo rule format from the planning that consumes it

`internal/combos/smart/smart.go` was 785 LOC. Two halves change for different
reasons: the rule **format** (decode, validate, encode, rewrite) and the
**planner** that turns rules into an ordered member list.

| File | LOC | Domain |
|---|---:|---|
| `smart.go` | 345 | The rule format: the kind/limit consts, `Rule`, `Candidate`, `RulePreview`, `PreviewResult`, `ruleWire` + `rule()`, `Validate`, `ValidateAll`, `DecodeRules`, `ParseRules`, `parseRules`, `EncodeRules`, `HasRules`, `AutoMembers`, `Reconcile`, `Preview` |
| `smart_plan.go` | 424 | The planner: `plan`, `buildPlan`, `compiled`, `compileAll`, `compiled.matches`, `matchGlob`, `normalizeRule`, `assignIDs`, `cloneRule`, `cleanIDs`, `unionIDs`, `removeIDs` |

No behavior, glob semantics, rule-ordering, or validation code changed.
Declaration set 31→31; the non-blank line multiset is identical apart from the
one extra `package`/`import` header.

A format change (a new rule kind, a stricter validator) now lands in one file;
a planning change (how members are ordered, how a glob matches) lands in the
other. `matchGlob` stays next to `compiled.matches` because that method is its
only caller — the matching semantics are the planner's, not the format's.

Refs #1516
