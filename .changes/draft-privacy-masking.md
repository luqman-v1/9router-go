The masking engine that lets a secret leave masked and come back restored.

## User-visible effect

Nothing yet — this is the engine, not the switch. It is off until the middleware that
drives it lands, and nothing in this change touches a request.

## The problem

magpie's Privacy Masking does a round trip 9router-go only half does:

> "With masking on, magpie swaps those values for placeholders on your computer before a request leaves it, and swaps them back in the reply. Your agent and your files keep the real values; the vendor never sees them."

and the details that make it work rather than merely detect:

- a value becomes `{{API_KEY_k3v9x2mq}}`, and every placeholder in the reply turns back into its value — **streamed text and tool-call arguments included**
- "A value gets the same placeholder every time, so the conversation, the prompt cache and thinking signatures stay valid. A value masked once is masked wherever it shows up later"
- values are held in memory only; the record keeps each value's kind, length and first characters

9router-go has the *detection* half. `internal/guardrails` runs a stored-secret gate over a detail row, and its `ActionMask` rewrites a span to the flat string `[REDACTED]` — which is unrecoverable. There is no way to put a value back, so nothing masks an outbound request and restores placeholders in the reply, and a prompt carrying a credential the provider was never meant to see goes upstream as written.

## The change

`internal/guardrails/masking.go` adds a `Masker` built on the detectors that already run:

- **`Mask(text)`** replaces every detected value with `{{KIND_8hex}}`.
- **`Unmask(text)`** puts every placeholder back.
- The placeholder's suffix is the first eight hex characters of the value's SHA-256, so the same value always produces the same placeholder — including from a `Masker` rebuilt between requests. That is the property that keeps a conversation's prompt cache and thinking signatures valid, and it is why the id is a hash rather than a counter.
- **`Records()`** keeps each value's kind, length and head, never the value. A value at or under the keep-length records no head at all rather than revealing the whole of it.
- **`Enabled()`** reports whether a Masker can actually find values. A nil or detector-less Masker is disabled, and a caller must read that as "masking cannot run" and hold the request — never as "there is nothing to mask".

Building on the engine rather than beside it is the point: a gateway's masking policy and its guardrails policy are one policy, so an operator's `Mask`/`Warn`/`Block` choice per kind applies to both, and the two can never disagree about what a secret is.

## Tests

- `TestMaskerRoundTripsAValue` — a value is replaced on the way out and restored on the way in, and what went out was not the value.
- `TestMaskerIsStableForTheSameValue` — one value, one placeholder, twice in a text and again from a rebuilt Masker.
- `TestMaskerLeavesCleanTextAlone` — a text with nothing detected is not rewritten.
- `TestMaskerRecordsNeverCarryTheValue` — the record carries the kind, length and head, never the value.
- `TestMaskerUnmaskRestoresInsideToolCallArguments` — a placeholder inside a tool-call argument is restored.
- `TestMaskerUnmaskRestoresAShorterValueCompletely` — a short value keeps no head.
- `TestMaskerDisabledEngineMasksNothing` — nil and detector-less Maskers report disabled and rewrite nothing.

One note for whoever wires this up: the engine runs detector *groups* — `pii`, `injection`, `secrets` — not detector names. An engine built with `"email"` runs nothing, which cost a round of red tests before it was found.
