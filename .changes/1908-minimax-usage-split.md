### refactor(dashboard): split the MiniMax Code usage transport from its plan parsing

`internal/handlers/dashboard/usage_minimax_code.go` was 689 LOC: the signed
transport that reads a MiniMax Code account, and the parsing that turns the
answer into credits, plan tier and window rows.

| File | LOC | Domain |
|---|---:|---|
| `usage_minimax_code.go` | 440 | Transport + entry: the site consts/table, the three sentinel errors and `miniMaxCodeRefusalError`, `accountRefused`, `fetchMiniMaxCodeUsage`, `miniMaxCodeFailure`, `miniMaxCodeIdentity`, the plan read (`miniMaxCodeReadPlan`), the workspace/membership calls, the signed requests (`signedMiniMaxCodeRequest`(+`Query`)), `miniMaxCodeMD5`, `encodeURIComponent`, and the envelope check |
| `usage_minimax_code_plan.go` | 267 | Parsing + presentation: `creditsQuota`, `epochMillis`, `planMessage`, `miniMaxCodePlanLabel`, `mergeMiniMaxCodePlan`, `parseMiniMaxCodeMembership`, `miniMaxCodeBalance`, `pickMiniMaxCodeField`, `miniMaxCodeWindow`, `miniMaxCodePlanWindows`, `miniMaxCodeWindowSpec`, `parseMiniMaxCodePlanWindows`, `miniMaxCodeRowSpent`, `miniMaxCodeWindowOf`, `miniMaxCodeWindowLabel`, `miniMaxCodeStatusText` |

No behavior, signing input, field name, or window rule changed. Declaration set
40→40; the non-blank line multiset is identical apart from the one extra
`package`/`import` header.

**Signing stays with the transport.** `signedMiniMaxCodeRequest` and
`miniMaxCodeMD5` compute the signature over the request the transport sends;
moving them beside the parser would separate what is signed from what is
verified. The parsing file has no network call in it at all, so its tests can
run against a literal.

### Lint on the moved code

Two `ST1005` findings on `"M Plan: %w"` / `"M Plan: HTTP %d"`. The text is
**kept verbatim** and carries `//nolint:staticcheck`: `miniMaxCodeFailure`
passes `err.Error()` straight into the `message` field the dashboard alert
shows the operator. Rewriting it to satisfy the linter would change what an
operator reads on screen — a behaviour change the request did not ask for. No
test or web source pins the string, so the only thing preserving it protects is
the operator's expectation.

Refs #1516
