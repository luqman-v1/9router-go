### feat(usage): read quota from upstream response headers

The quota tracker can now learn a provider's quota from the response headers of
the normal chat call instead of a bespoke usage endpoint. A provider opts in by
declaring `QuotaHeaders` on its registry entry (`megaseek` ships the
`x-quota-*` preset), or an operator overrides the names per connection with
`providerSpecificData.quotaHeaders`.

- Capture rides `proxy.ForwardOpenAI`, so it covers success, error and retry
  responses on every OpenAI-compatible lane, including the daily-quota `429`.
- A partial header set never synthesizes a zero: fields merge into the last
  known reading, and a window rollover drops the old counters instead of
  pairing them with the new reset.
- Malformed values are ignored and capture can never fail or delay a request.
- `GET /api/usage/{connectionId}` serves a fresh reading from the cache with
  `"source": "response-headers"` and falls back to the existing fetchers when
  none is available. Connections of providers with a header preset appear in
  the tracker even without a usage fetcher.
