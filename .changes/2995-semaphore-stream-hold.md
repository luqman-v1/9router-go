## Why

Issue #2927: the resilience account semaphore was released at header time on
streams, against `Controller.Reserve`'s own "duration of the request" contract
(internal/resilience/controller.go). For a streamed turn the request is far
from over when headers arrive — the generation runs for seconds to minutes
afterward — so the per-account concurrency gate bounded header handshakes, not
in-flight generations: N staggered streams against one account grew without
bound while the configured concurrency limit said otherwise, and upstream-side
concurrent-connection limits were what actually tripped. (The provider-scope
slot in `fallback_forward.go` holds via defer; only the resilience account
gate was early.)

## What changed

`internal/handlers/chat/forward.go` — the account slot now releases when the
request is actually over:

- non-stream path: unchanged, released at header time (the reply is complete);
- stream path: `defer release()` — the slot frees when `forwardRequest`
  returns, i.e. when the SSE relay ends. The defer is registered before the
  body closer so it runs after the response is fully consumed.

Tradeoff, deliberate: a long stream holds its account slot for the relay's
whole duration. That is the documented contract — the concurrency cap exists
to bound in-flight work per account, and header handshakes are not the work.

## Test plan

- `TestForwardRequest_StreamHoldsAccountSlot` (new): concurrency limit 1, two
  concurrent streaming requests against the same account — asserted the
  second's dial waits until the first stream's relay finishes (observed 2
  concurrent upstream dials before the fix, 1 after).
- `TestForwardRequest_NonStreamReleasesSlot` (new): a completed non-stream
  request has released its slot by the time `forwardRequest` returns.
- `go test ./internal/handlers/chat/ ./internal/resilience/` green;
  `./internal/proxy/` green except the known environmental
  `TestOpenCodeProjectIDForDir`.
- `gofmt -s`, `go vet`, `golangci-lint --new-from-rev=origin/main` clean;
  `make cross-check` green on all six targets.

No upstream parity note: this is a gateway-internal admission-control
contract, not a `/v1/*` or `/api/*` wire behavior.
