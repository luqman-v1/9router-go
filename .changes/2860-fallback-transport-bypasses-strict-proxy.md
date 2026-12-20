### fix(proxy): strict-proxy requests must not fall back direct from FallbackTransport

- A request marked `WithStrictProxy` whose ambient proxy refused was replayed
  direct from inside `FallbackTransport.RoundTrip`, below `doRequestOnce`'s
  strict gate — the upstream got the host's real IP and nothing was logged,
  the exact outcome the direct-replay rules forbid (decolua/9router#4333).
- The replay is now gated on `strictOnly(req.Context())` in the transport
  itself and the refusal is surfaced through a `log.Warn` instead of a silent
  direct answer.
- Pinned by `TestFallbackTransport_StrictProxyForbidsDirectFallback`, which
  fails on the old code (direct server answers) and passes after (0 hits, the
  proxy error propagates).
