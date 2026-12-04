### refactor(providers): split the error rules into generic and provider-scoped tables

The classification table was one flat list where a rule carrying a `Provider:`
field was matched by the same loop as every generic rule. Nothing stopped a
vendor's own code from being added as a generic rule, and a generic rule is
checked before the generic ones below it — so one vendor's code decided the
verdict for every provider.

What that looked like in production: free-pi's hourly-cap wording
(`rate_limit_exceeded`, added for #1049) matched Kiro's CreateResponse 429
first and froze every provider at a flat 5s cooldown with no growing backoff.
CodeBuddy's numeric codes (`11158`, `14018`, `11140`, #856) parked any
provider's account for two minutes or half an hour when a body quoted them.

- `ErrorRule` no longer has a `Provider` field, so a provider-scoped rule has
  nowhere to live in the generic table.
- `ProviderErrorRules` holds the per-provider verdicts and is consulted before
  `ErrorRules`. CodeBuddy's codes are read on both CodeBuddy lanes (they share
  one executor); free-pi's hourly and daily codes on free-pi.
- `insufficient_quota` and `billing_error` stay generic: they are the shared
  credit vocabulary of the openai/azure/new-api families as well as free-pi's
  daily cap, and scoping them would leave every other provider's spent balance
  on the 30s transient default.
- The eight duplicated CodeBuddy blocks (the same eight rules listed twice in
  one table, where the second copy could never match) are gone.

Verified: `go test ./internal/...` green, `go vet ./internal/providers` clean.
The new `TestErrorRulesKeepVendorCodesOutOfTheGenericTable` fails on the base
tree (four vendor codes in the generic table) and passes with the split;
`TestClassifyError_CodebuddyCodesStayOffOtherProviders` pins that the same
bodies no longer decide anything for an unrelated provider.
