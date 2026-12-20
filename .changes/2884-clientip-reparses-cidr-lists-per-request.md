### perf(auth): cache parsed trusted-proxy and Cloudflare CIDR lists

- `LoginClientIP`/`ClientCountry` re-parsed `TRUSTED_PROXIES`, the default
  trusted-proxy list and the 22 Cloudflare CIDRs on every call — on the global
  middleware chain (EnforceBlockedIP + CaptureClientIP) that was up to 3x per
  request, roughly 30 prefix parses each time.
- The constant lists now parse once behind `sync.Once`; `TRUSTED_PROXIES` is
  memoized keyed on its raw env value (env is fixed for the process lifetime in
  production, tests flipping it still re-parse).
- `ParseCIDRList` stays exported and unchanged. Warm-path benchmark:
  4076 ns/op, 3 allocs/op → 478 ns/op, 1 alloc/op; pinned by the new
  XFF-hop semantics test and `AllocsPerRun` warm-alloc assert.
