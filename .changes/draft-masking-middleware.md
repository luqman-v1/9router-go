The middleware that drives the masker over the request path, and a nil-store panic fixed.

## User-visible effect

Still off by default — a `Switch` drives it, like the guardrails Inbound tap beside
it. With it on, a request's body leaves the machine masked and the reply comes back
with its values restored, streamed deltas included. When it is on and cannot run,
the request is held with 503 rather than sent as written.

## The middleware

`Masking(store, audit, sw)` is the other half of magpie's Privacy Masking, and the
two halves only work together so they live in one middleware: a request leaves the
machine with values replaced by placeholders, and the reply comes back with every
placeholder turned back into its value.

- The request body is decoded, walked and masked with `MaskJSON`, then rendered
  back with `MarshalMasked`, so only the strings a detector matched are touched.
- `RestoreWriter` wraps the response. It buffers at SSE event boundaries, because
  a placeholder split across two deltas is not a placeholder in either one, and
  holds a tail that could be the beginning of a placeholder that has not finished
  arriving. That hold is bounded by the longest plausible placeholder, which is what
  makes it a decision rather than an unbounded buffer.
- A body over the cap, a chunked body over the cap, and a body that is not JSON are
  each left as they came rather than truncated or guessed at — the same choices the
  guardrails inbound tap already makes, so one policy governs both.

## The panic this fixed

`resolve` dereferenced a nil `PolicyStore`, so any caller that had not wired one —
a test, or a build with the feature off — took the whole gateway down over a
missing dependency. It now returns `ErrNoPolicyStore`. This affected the guardrails
`Inbound` tap as much as this middleware, which is why it was fixed at the root
rather than guarded around at each call site.

## Two bugs my own tests caught

1. `RestoreWriter` read `frame.Bytes()` and then reset and rewrote the frame, which
   reuses the same backing array — so the slice it was still reading was clobbered
   underneath it. `TestRestoreWriterRestoresAcrossChunks` found it.
2. `holdPartialPlaceholder` searched for the last `{`, which finds the *second*
   brace of an opening pair, so a real `{{` was never recognised as the start of a
   placeholder. It now searches for the opening pair.

## Tests

- `TestRestoreWriterPutsBackAWholePlaceholder` — a buffered response round-trips.
- `TestRestoreWriterRestoresAcrossChunks` — the streamed case, delivered in pieces,
  which is the subtlety this feature lives or dies on.
- `TestRestoreWriterNeverEmitsAPartialPlaceholder` — no half of a placeholder
  reaches the client.
- `TestMaskingMiddlewareFailsClosedWithoutAnEngine` — masking on and unable to run
  answers 503 and forwards nothing.
- `TestMaskingMiddlewarePassesThroughWhenOff` — a switch that is off leaves both
  directions untouched.
- `TestHoldPartialPlaceholderPinsTheBound` — the hold is bounded.
- `TestResolveForRequestWithNoStoreDoesNotPanic` — the nil store is an error.
