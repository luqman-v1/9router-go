The trailing-usage repair half of the usage-evidence work, which was missing.

## User-visible effect

No change to what is stored for a provider that reports both counters. What
changes is what happens when a trailing receipt reports only an output count: the
input count the gateway fills is now tagged `estimated` in the stored row, so a
usage page can tell a provider count from a gateway guess, and a total derived
from a repaired input is no longer indistinguishable from a reported one.

## What was already there and what was not

The first half of #1758 landed earlier: `usageEvidence`, `usableTokenCounter`,
`estimateUsageEvidence` and the JSON tail that rides in the existing `tokens`
column, with four of the issue's six named tests passing.

The second half had **no implementation at all** — `deriveUsageEvidence`,
`repairTrailingInput` and `resolveTrailingUsageSummary` did not exist anywhere in
the tree, so the two defects the issue names were still live.

## The change

- `repairTrailingInput(usage, requestBody)` — fills a missing input count from the
  request-body estimate and reports whether it did. It fills nothing else, and
  with no body it leaves the row alone rather than inventing a number.
- `deriveUsageEvidence(usage, requestBody, respContent)` — the derivation the
  issue names, built on the existing `estimateUsageEvidence`.
- `resolveTrailingUsageSummary(receipt, prior)` — merges the last cumulative
  receipt. An output-only receipt keeps the prior reported input count; a receipt
  with no usable counter produces nothing rather than fabricating a summary.
- `reportedTotalFrom(receipt)` — reads a provider's own `total_tokens` from the
  receipt, kept apart because `translator.OpenAIUsage` has no total field and the
  gateway computes its total from prompt+completion.

`logUsage` repairs before deriving and tags a repaired input as estimated by
hand. That second step is not redundant: a filled input arrives as a positive
count, which the derivation would otherwise read as reported and store as a
provider count — the exact confusion the issue is about.

## One rule the codebase cannot deliver yet, stated plainly

The issue requires "a reported `0` stays reported and is never replaced by an
estimate". `translator.OpenAIUsage` is a typed struct with no presence
information, so an explicit zero and an omitted field arrive identically, and no
function reading that struct can tell them apart. `resolveTrailingUsageSummary`
carries a reported value forward because it reads the receipt, where the provider
did say the field was there.

Delivering the stronger rule needs presence information carried from the parser
into `OpenAIUsage` — a field per counter, or a `json.RawMessage` the receipt path
keeps. That is a real change with a wide blast radius and it is not in this PR;
the limitation is recorded in the code and in the test that pins what is true
without it, rather than left as a silent gap.

## Tests

Seven tests, written red first (the three symbols were absent, which is how the
issue predicted they would fail):

- `TestDeriveUsageEvidence` — the output-only receipt case, the input-only case,
  and both-missing, each with the source and the numbers it must produce.
- `TestDeriveUsageEvidenceWithNothingToEstimateKeepsZero` — a zero with nothing to
  estimate from stays zero and reads unknown.
- `TestRepairTrailingInput*` — fills only what is missing, declines without a
  body.
- `TestResolveTrailingUsageSummary*` — the merge rules, and that a receipt's own
  `total_tokens` does not corrupt the counters.
- `TestReportedTotalFrom*` — a total is read only where the receipt states one.

No schema change: the evidence rides in the existing `tokens` JSON column, so
SQLite and PostgreSQL are untouched.
