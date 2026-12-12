### feat(zcode): claim campaign plans from the quota tracker

ZCode hands out campaign grants (e.g. "Weekend Build", 100M GLM-5.4 tokens)
through a banner in its own app. The gateway already reads this account's
quota, but there was no way to see or claim those plans from the dashboard.

- The ZCode usage read now also queries the claim preview
  (`/api/v1/zcode-plan/billing/preview`) and attaches the claimable plans to
  the connection's usage response. A preview failure never hides the quota
  rows.
- Two new connection routes, `GET`/`POST /api/usage/{connectionId}/zcode-claim`,
  list the claimable plans and post one claim
  (`/api/v1/zcode-plan/billing/claim`). Claims are serialized per connection
  so a double submit cannot spend the same grant twice, and the upstream
  failure codes (1001-1005: not found, unavailable, already claimed,
  ineligible, daily quota exhausted) are surfaced with the server's own
  message.
- The quota tracker rows get a ZCode claim button that opens a chooser with a
  confirmation step; a successful claim refreshes the connection's quota.

Known limit: when the account's request verification is enabled, upstream
requires an Aliyun captcha header that only the ZCode app can mint, so the
claim is answered with the server's refusal message instead.
