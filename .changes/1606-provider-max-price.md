### ✨ FEATURE: `provider.max_price` — a client-set price ceiling

- A request can now cap what it is willing to pay. The `provider` object in
  the body of `/chat/completions`, `/messages` or `/responses` accepts
  `max_price: {"prompt": 1, "completion": 2}` — USD per million tokens,
  per axis — the OpenRouter contract this gateway's provider object already
  follows.
- **The ceiling is a removal rule, not a ranking.** A combo member whose
  list price is over the cap never receives a request at all, exactly as
  `ignore` removes one — not a failed attempt followed by a fallback, which
  is what an expensive model otherwise looks like from the client side. It
  never reorders the survivors and never substitutes a model that is not in
  the combo, so the operator's combination stays authoritative about *what*
  may serve a request and the client only decides what it will pay for.
- **A single-model request over its own ceiling fails 400 naming the cap**,
  the same fail-closed shape `only` and `ignore` use, rather than silently
  spending on a model the client called too expensive.
- **Both axes are optional and the boundary is inclusive** — `{"prompt":1}`
  caps input only and says nothing about output, and a model priced exactly
  at the cap survives. The axes are pointers so `{"max_price":{}}` arms
  nothing; a plain float64 would read that as a zero ceiling and 400 a
  request that asked for no cap.
- **A model with no price row is refused, not waved through.** A ceiling
  that cannot be checked on a candidate is not a ceiling, and the reference
  documents the same behaviour ("`max_price` … will prevent your request
  from running if the price is not available"). Free models price at zero
  and always pass.
- **It covers every path that adds candidates**, because it goes through
  the same filter the existing steer already needed: combo members, the
  capacity-adapter pool, and the fallback combos' freshly flattened members
  after the primary exhausts. An expensive provider cannot become reachable
  through any of them.
- **It is part of both cache keys.** A cached answer to an uncapped request
  is never served to a request that capped its spend, while an identical
  repeat of the same cap still hits.
- **It costs nothing on a request that does not ask for it.** The field is
  parsed only when the body carries the object, and an unarmed `max_price`
  leaves the request on its historical path while a malformed one is dropped
  and the remaining preferences still apply, so a steer-less body is still
  byte-identical through the strip the exact-prompt cache keys on.
- `docs/provider-preferences.md` documents the field and the semantics
  above; `max_price` moves out of the "Not in v1" list it had sat in, with
  the remaining deferred fields (`sort`, `zdr`, `require_parameters`,
  `quantizations`, `data_collection`) unchanged.

Verification: `go test ./internal/handlers/chat/` — table-driven cover of
the parse (both axes, one axis, empty object, malformed value), the
candidate filter (input cap, output cap, unpriced candidate, exact-boundary
survival, free model, every-candidate-exceeds error, composition with
`only`), the single-model gate (over input, over output, under), and
`canonical()` proving an armed ceiling reaches the cache key while an
unarmed one changes nothing. `go test -tags=integration
./internal/integration/` — five cases through the production router
(`app.ProvideRouter`, real SQLite, fake upstreams): the expensive combo
member receives zero requests and the cheap one answers, an over-ceiling
single model is a 400 naming `max_price` with no upstream call, an
under-ceiling single model is served, an unpriced model is refused, and an
empty ceiling object leaves the request on its historical path. Every new
case fails on a pristine `origin/main` worktree; the two control cases pass
there, which is what pins them as controls rather than as new behaviour.
Full `go test ./...`, `go vet ./...` and all six `CROSS_TARGETS` pairs build
with `CGO_ENABLED=0`.