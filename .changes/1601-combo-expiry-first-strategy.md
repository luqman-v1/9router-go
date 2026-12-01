### Added

- **`expiry-first` combo routing strategy** (OmniRoute@v3.8.54 parity, `open-sse/services/combo/quotaScoring.ts` `scoreExpiryFirstQuota`, legacy branch — the gateway stores no burn telemetry). A combo on this strategy is ordered so the account whose quota is about to be thrown away is tried first: `score = usable / hoursUntilDeadline`, where `usable` is the tightest finite remaining fraction across the account's windows (nested windows all decrement together, so the most constrained one bounds what can be spent) and an exhausted finite window scores `0`. The deadline is the nearest reset of a non-session window when one reports a reset — a 5h session refills many times before a weekly cap resets, so its reset only sets the deadline when it is the only window or no longer window reports one (upstream #18541). `hours` is floored at 0.25 so an imminent reset cannot divide by ~0; with no reset anywhere the score is the bare leftover; with no usable window it is `nil`, which ranks neutral `0.5` exactly like `OrderByTokenmaxxingScores`. Verified with `go test ./internal/handlers/chat/...` and `web/e2e/combo_expiry_first.test.ts`, which fails on `15da69d3c` (the option is absent from `COMBO_STRATEGIES`) and passes with the change.
- The dashboard's combo card hides "respect stored order" for `tokenmaxxing` and `expiry-first`, which rank the models themselves — the backend already exempted both from the stored order.

### Changed

- The connection → `[]QuotaWindow` collection in `tokenmaxxing.go` moved into `resolveProviderTokenmaxxingQuotas`, now shared by the tokenmaxxing and expiry-first scorers so the two strategies cannot drift apart on how a window is read. No behaviour change to `tokenmaxxing`.

### Divergences from OmniRoute@v3.8.54

Deliberate departures from `scoreExpiryFirstQuota`, recorded per AGENTS.md §1
("OmniRoute is secondary") and §7.6:

- **Past resets are dropped.** OmniRoute scores a window whose `resetAt <= now`
  with a negative `msLeft` clamped by the 0.25h floor; here that window is
  discarded, since a reset already behind us says nothing about what is about to
  be thrown away.
- **Stable descending sort, no 5% tie band, no LRU rotation.** OmniRoute
  shuffles near-equal scores and rotates the winner; here equal scores keep the
  stored model order.
- **Legacy `usable / hours` branch only.** The gateway persists no burn
  telemetry, so OmniRoute's burn-aware branch has no input and is not ported.

A `nil` score (no usable window) ranks neutral `0.5`, matching
`OrderByTokenmaxxingScores`.