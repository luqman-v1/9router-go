### Transport: make the upstream connect/header timeout operator-configurable

The chat transport has no overall timeout (so long streams are not cut short),
but it does bound how long it waits for an upstream's response headers. That
value was hardcoded to 2 minutes. A large prompt can spend longer than that in
prefill before the provider writes its first byte, and the turn then died with
`timeout awaiting response headers` even though the upstream was healthy.

- Read `FETCH_CONNECT_TIMEOUT_MS` (milliseconds) when the transport is built.
  Upstream decolua/9router uses the same variable for its fetch connect timeout,
  so an operator setting it for the JS gateway gets the same behaviour here.
- Keep the 2-minute default, ignore unset/invalid/non-positive values, and clamp
  the override at 30 minutes so a typo cannot disable the dead-connection guard.
  The clamp is applied in milliseconds before the value is converted to a
  `time.Duration`, so an overflowing input (e.g. `9223372036855`) cannot wrap
  to a negative nanosecond count and slip past the ceiling.
- Resolve the value at `NewTransport` time rather than in the package var: the
  `.env` file is synced into the process environment by `main()` after package
  init, so an init-time read would miss it. An explicit per-call
  `ResponseHeaderTimeout` still wins over the env override.
- Add `FETCH_CONNECT_TIMEOUT_MS` to the viper→env sync list and document it in
  `.env.example`, with table-driven tests for the resolver and the transport
  wiring (default overridden, explicit value preserved, unset keeps the default).
