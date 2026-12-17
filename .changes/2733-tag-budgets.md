### feat(budget): tag-based spend budgets

- Requests carry tags in `metadata.tags` (plus an optional per-key `defaultTag` every request on the key inherits), and each tag can carry its own spend ceiling in the new `tagBudgets` setting — spend capped per cost center / project without minting a new key (#2716).
- A tag whose measured spend has reached its ceiling refuses the request with the key budget's 402 shape (`billing_error` / `payment_required`, `X-Budget-Limit` / `X-Budget-Spent`, `Retry-After` from the window reset), before any dispatch or cache answer.
- Windows reuse the `budgetPeriod` vocabulary (daily/weekly/monthly/total) and the ledger-based semantics: spend is a SUM over `usageHistory` rows the requests themselves wrote (new `tags` column), no reset cron.
- Zero-footprint default: no tags, no configured `tagBudgets`, or no key leaves every request byte-identical to today's behavior, and a failed ledger read fails open like the key budget's.
