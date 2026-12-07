### fix(combo): rotate the account on a pre-output billing-quota frame

A 200 event stream whose first frame carried a structured billing-quota code
(`error.code`/`error.type` of `insufficient_quota` or
`credit_balance_exhausted`) was credential-scoped: no output had been
committed, so the failure was reversible — yet the combo stopped the chain and
parked the model instead of rotating the account.

- The SSE relay now splits a structured billing-quota frame on reversibility.
  Before any output the frame is swallowed whole — no gateway error frame
  stands in for it, so the client sees nothing — and the turn reports the new
  `ErrStreamingPreOutputQuota`. The chat and messages combo loops answer it by
  parking the sick account on the quota cooldown and serving the next member.
- A billing-quota frame arriving after output was relayed keeps the committed
  content, relays the gateway's error frame, and reports the in-band stop, so a
  committed turn is never retried on another account.
- Generic in-band errors (numeric code) keep the existing contract: the error
  frame is committed to the client and the chain stops without failing over.

Upstream prior art: CLIProxyAPI b2e331626229f4bff380545303077596e0fe10df.

Refs #1774