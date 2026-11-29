### Antigravity quota tracker: reported plan badge and honest reset copy

- The Antigravity card now draws the tier the usage response already reports as
  a badge in the card header, the same badge the Codex and Claude cards use, and
  stops rendering a plan named `Unknown` when the provider reported no tier.
- A quota row with no reset timestamp reads `Reset time unknown` instead of
  `N/A`: missing reset information is not an exhausted or inapplicable window,
  and the row's remaining percentage is untouched.
- Verified with fixture-backed unit tests (`web/src/components/quota/antigravityPlan.test.ts`,
  `web/src/lib/planBadge.test.ts`) and a Chromium regression
  (`web/e2e/antigravityQuotaCard.test.ts`) that fails on the base build for both
  the badge and the reset copy; before/after card screenshots attached to the PR.
