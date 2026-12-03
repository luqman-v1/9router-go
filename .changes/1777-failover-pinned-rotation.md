### Fail over when a pinned account is rate-limited or the upstream errors

- A provider-node prefix resolves to one connection and pins the request to it.
  That pin used to be a one-shot attempt: a 429 (or a 5xx) on the account the
  prefix resolved to ended the turn even when the node fronted a three-account
  rotation. The pin is now the **first** candidate of the normal account loop
  instead of a bypass of it, so a retryable refusal walks the remaining
  accounts. Probe requests stay pinned to the account they are testing.
- A transport failure (connection reset, TLS, DNS, refused dial) and an
  unclassified 5xx such as 500 now retry the next account of the same provider
  for that request. Neither parks the credential: a provider-wide outage is not
  an account fault, and parking every account would turn one bad minute into a
  full rotation outage. Retryable statuses keep their existing cooldown and
  locking behaviour, and a committed response writer, a client hangup or the
  gateway's own deadline still ends the request immediately.
- That transport/unclassified-5xx rule is not restricted to pinned requests: it
  runs in the shared account loop for every provider, because the same dial,
  TLS, DNS or egress failure can make one account unusable while its siblings
  still work. It is bounded by the request deadline and the connection count,
  and it only fires while the response writer has no committed bytes; a read
  timeout after the upstream accepted the request can still bill that turn
  twice, the same ambiguity the existing retryable-status path carries. Stated
  here so the broader scope is a deliberate trade-off, not an accident.
- A pinned connection whose assigned proxy pool cannot serve keeps failing
  closed. Nothing left the process, so advancing to another account would send
  the request over an egress the operator did not choose for that request; the
  new test pins that the healthy sibling is never tried.
- `TestFreePiForward_SendsSessionHeadersAndLeavesBodyAlone` now stubs
  `/client-version` instead of dialing the live feed, so the header assertion is
  offline and deterministic (AGENTS.md §5.C).
- Verified with new unit tests and a feature integration case: a pinned 429, a
  pinned 500 and a refused dial on the first account each reach the healthy
  account behind the pin, while a pinned account whose assigned pool cannot
  serve returns its refusal without touching the healthy sibling. The
  integration case drives the real router
  (`internal/integration/pinned_failover_test.go`) rather than calling the
  handler directly. All of them fail on the previous `fallback.go` and pass
  with the fix; the full `go test ./...` and `make test-integration` suites are
  green.
