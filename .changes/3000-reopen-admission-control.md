## Why

Issue #2936: the transparent stream-recovery reopen re-dialed upstream with
no admission control — the reopen closure called `forwardUpstream` directly,
bypassing `resilienceAdmit`, the provider attempt slot, `TrackPendingRequested`
and `RecordAttempt`. Up to `StreamRecoveryMaxEarlyRetries` (4) extra concurrent
dials per request were invisible to every concurrency limit, and they
clustered exactly when a provider was truncating under load — the moment the
account semaphore is supposed to shed load.

## What changed

`internal/handlers/chat/forward.go` (reopen closure) +
`internal/handlers/chat/resilience_admit.go` (two small helpers):

- the reopen closure calls `h.resilienceAdmit(ctx, provider, cfg)` before
  `forwardUpstream`; a refusal (breaker open or semaphore full) returns an
  error, and the recovery gives up exactly as it does for any other reopen
  failure;
- the slot rides the returned body's Close via `releaseOnCloseBody` — the
  reopened dial holds its slot exactly as long as the body it opened;
- each reopen is appended to the request's fallback attempt log via
  `recordReopenAttempt` (provider, model, status, latency); no recorder on
  the context no-ops.

## Test plan

- `TestForwardRequest_StreamRecoveryReopenAdmitsThroughSemaphore` (new): a
  full account semaphore at reopen time makes the recovery give up instead of
  dialing (2 upstream hits before the fix, 1 after).
- `TestForwardRequest_StreamRecoveryReopenRecordsAttempt` (new): a successful
  reopen appears in the attempt log and its slot is free once its body closed.
- Full `internal/handlers/chat` + `internal/resilience` suites green;
  `make cross-check` green on all six targets; golangci-lint
  `--new-from-rev=origin/main` clean.

No upstream parity note: gateway-internal admission control around the #2713
recovery lane, not a `/v1/*` or `/api/*` wire behavior.
