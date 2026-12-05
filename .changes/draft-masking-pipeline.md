The masking pipeline: masking a request body, and the fix for the detector-name footgun.

## User-visible effect

Still nothing on the wire — this is the pipeline a caller drives, not the middleware
that calls it. What changes for a policy writer is that naming one detector now
works.

## The detector-name footgun, fixed

`NewEngine` runs detector **groups** — `pii`, `injection`, `secrets` — because the
detectors are declared in three lists. An operator who names one detector, as the
settings surface invites them to, got an engine that ran **nothing**: the name
matched no group and every group's run was silently skipped.

For a security policy that is the worst failure mode there is — the operator
believes they enabled a detector and no request is ever checked. `NewEngine` now
resolves a detector name to the group it belongs to, so both spellings work and
`["email"]` behaves like `["pii"]` for the email detector's findings.

## The pipeline

`MaskJSON` walks a decoded payload and masks every string value at every depth,
returning the `Masker` that recorded the mapping so the response can be restored.
`UnmaskJSON` walks the same shape back. Both walk the payload the way
`Engine.ScanJSON` does, so the gateway never re-serialises a structure it does
not understand, and only the strings a detector matched are touched.

The rule that carries the safety is magpie's: **"If masking is on and can't run, the
request is held back (503), never sent as written."** A nil or disabled `Masker`
with masking requested returns `ErrMaskingUnavailable`, which a caller maps to
503. A pass-through there would be a policy failure wearing the costume of a
degraded success.

`MarshalMasked` renders the masked payload so each call site does not re-implement
the same error handling.

## Tests

- `TestMaskJSONRoundTripsTheWholeBody` — masking at every depth, the unrelated
  fields surviving, and the same Masker restoring all of it.
- `TestMaskJSONFailsClosedWithoutAMasker` — nil and disabled Maskers return the
  sentinel error, not a pass-through.
- `TestUnmaskJSONWithNothingMaskedLeavesTheBodyAlone` — a body with no
  placeholders is not rewritten.
- `TestNewEngineAcceptsADetectorName` — a detector name and its group give the
  same answer.

## What is still not here

The middleware that calls this on the request path, the streamed restoration
across SSE chunks and tool-call arguments, and the opt-in switch. #1929's body
lists them; this lands the pieces they are built from.
