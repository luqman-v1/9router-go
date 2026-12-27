### Changed

- Perplexity (`perplexity` and `perplexity-agent`): send `X-Pplx-Integration: 9router-go` via `StaticHeaders` for integration attribution on Perplexity's own API (deliberate divergence from upstream `decolua/9router` `main`, not an upstream-parity change).
