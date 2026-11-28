### ✨ FEATURE: Request-level provider routing preferences

- **A client can now steer which providers serve one request.** Pass a
  `provider` object (`order` / `only` / `ignore` / `allow_fallbacks`) in the
  body of `/chat/completions`, `/messages` or `/responses`, the contract
  OpenRouter made standard for multi-provider routers: a combo's member
  list is filtered and reordered by the steer, so `{"ignore":["deepseek"]}`
  removes that member from the candidate set entirely — the excluded
  upstream receives no request, not a failed attempt and a fallback.
- **A single-model request the preferences exclude fails 400 naming the
  steer**, rather than silently routing to the provider the client asked to
  avoid. An empty survivor set is an error everywhere, never a silent
  fall-through to the unfiltered list.
- **`allow_fallbacks: false` turns `order` into a hard allowlist** — with
  it set, nothing outside the order list may serve the request; unset it
  defaults to true and `order` is a preference. Provider ids match the
  canonical spelling either way (`oa` and `openai` are one name), and a
  combo member on a custom provider node matches by that node's id.
- **The object never leaves the gateway.** It is parsed once per request
  and stripped before translation, dispatch and cache hashing, so a strict
  upstream never sees the client-only field. A body without the object is
  not re-parsed at all — the steer costs nothing on the request path, and a
  malformed object is ignored rather than failing a working request.
- **Provenance: OpenRouter's provider preferences object.** This is a
  native feature, not an upstream parity port; `sort`, `zdr`, `max_price`
  and `data_collection` are deliberately out of v1 — the combo strategies
  and the breaker/health stack already own load selection, and those
  fields would duplicate a decision the operator can already configure.

Verification: `go test ./internal/handlers/chat/` — table-driven cover of
the parse, the strip, the candidate filter (only / ignore / order /
hard-order / alias / node-prefix / empty-set error), resolution through
combos and single models, and a handler test that dials a mock upstream
and asserts the forwarded body carries no `provider` field while an
excluded provider answers 400. `go test -tags=integration
./internal/integration/` — four cases through the production router
(`app.ProvideRouter`, real SQLite, fake upstreams): `ignore` steers a
two-provider combo and the excluded upstream receives zero requests,
`only` rejects an excluded single model, `order` + `allow_fallbacks:false`
never attempts the out-of-order member, and the object steers the
`/v1/messages` lane as well. Full suite: `go test ./...` plus the
integration suite pass; the only failures on this host are reproduced
identically on a pristine `origin/main` worktree (documented host-DNS and
live-daemon-port cases). All six `CROSS_TARGETS` build with `CGO_ENABLED=0`
and `govulncheck` reports nothing.

## Review round (changes requested, now fixed)

- **The steer now reaches both cache keys.** `BuildCacheKey` and
  `HashRequest` take the canonical steer bytes (a nil steer adds nothing, so
  every pre-steer key is byte-identical), and the handler puts it on the
  context so the shared forward path stores under the same key it looked up
  with. Resolution still runs after the cache read, so a cached answer for a
  retired model still serves — the steer separates the namespaces instead.
- **The strip is a token-level splice, not a map round-trip.** A
  `map[string]any` decode turned integers past 2^53 into float64
  (`9007199254740993` → `...992`) and re-marshalled non-deterministically,
  breaking the exact-prompt key on precisely the bodies this feature
  touches. The new implementation streams jsontext tokens and copies every
  non-`provider` member verbatim.
- **Single-model requests on a custom provider node match the prefix.**
  `resolvePrefixProvider` resolves to the node's id, so a client steering by
  the prefix it typed (`ignore:["bn"]`) failed open. The single-model check
  now consults the same prefix→node map the combo path uses, matching either
  spelling.
- New tests: steer-separation cases in `internal/semanticcache` and
  `internal/promptcache`; number-preservation and byte-stability cases on the
  strip; prefix-spelling cases on both matchers; and two integration cases —
  the reviewer's live probe (two requests differing only in steer, caches
  armed, excluded upstream must receive nothing, and an identical repeat
  still hits) and the node-prefix single-model exclusion. Each fix was also
  proven failing-on-prefix by reverting it in place and re-running the case.

## Second review round (Copilot — 8 findings, all fixed)

- **Capacity adapters now face the steer.** The adapter pool prepends a
  capable model from another provider when no combo member can serve the
  request's modality; that injection was an escape hatch around the filter.
  Every augmentation site on all three lanes now runs the same
  `enforcePrefs` gate, and an empty survivor set is a 400 before dispatch.
- **A node-prefix lookup error fails closed.** `nodePrefixToIDMap` returned
  an empty map on a query error, which silently dropped the node namespace
  from matching. The error now propagates and the steered request is
  rejected rather than possibly routed to an excluded node.
- **The parse is token-level, not a byte precheck.** A key written with
  escapes (`"prov\u0069der"`) defeated `bytes.Contains`, so the steer was
  neither applied nor stripped and the field leaked upstream. One scan
  (`providerMemberValue`) finds the member by its unescaped name; the strip
  splices only when it is present, so a steer-less body stays byte-identical.
- **Custom prefixes are no longer alias-folded in matching.** A node
  registered under `oa` is not OpenAI, and folding the prefix through the
  alias table excluded it as if it were. The prefix spelling is now matched
  literally, while a steer token matches both its literal and alias
  spellings — a token that is both can never exclude less than either
  reading.
- **The surviving combo member is resolved, not split.** `splitProviderModel`
  handed the Messages/Responses setup the prefix (`bn`) instead of the node
  id and connection, so the primary could be translated with the wrong
  provider format and limits. `kept[0]` now goes through `resolveModelEntry`.
- **The request order outranks the strategy.** The combo fallback loop runs
  the operator's strategy (smart, tokenmaxxing, cascade, rotation) after
  resolution, and any of them can reorder again. The client's order is
  reapplied after the strategy, before the capability and bench passes, so
  its first choice is tried first.
- **The Responses lane is covered.** A new integration case steers
  `/v1/responses` with the provider object, asserts routing, and asserts
  the forwarded body carries no `provider` field; a second case pins the
  400 on an excluded single provider.
- Verification: `go test ./internal/handlers/chat/` (unit), the full
  integration suite, and `go test ./...` pass locally except this host's
  documented environmental failures (identical on a pristine `origin/main`
  worktree: host-DNS resolver, live daemon on port 20130, and a stale
  `web/dist`). All six `CROSS_TARGETS` build with `CGO_ENABLED=0`;
  `govulncheck` reports nothing. The adapter-bypass and Responses-lane
  cases were each proven failing on the pre-fix behaviour by reverting the
  fix in place; the order case is unit-covered through `prefs.reorder`.

## Third review round (Copilot + owner re-review, all fixed)

- **Fallback combos face the steer.** A configured fallback combo runs
  after the primary exhausts, and its freshly flattened members never
  passed the request's preferences — an `ignore`d provider was reachable
  through that recursion. Both fallback sites (chat and messages loops)
  now filter the flattened members with the same `filterCandidates` and
  skip the fallback on an empty survivor set (or on a prefix-map lookup
  error, which fails closed). Pinned by
  `TestProviderPreferencesCoverFallbackCombos` through the production
  router; proven failing-on-prefix by removing the filter.
- **The order rank no longer alias-folds a node prefix.** `orderCandidates`
  ranked `oa/...` as OpenAI when a node was registered under the prefix
  `oa`. The prefix spelling in the rank fallback is now literal, matching
  the filter; pinned by two unit cases (not folded / still ranks when
  spelled literally).
- **The absent case no longer walks the body.** `providerMemberValue` gates
  on the literal key OR any `\u` escape — an escaped spelling always
  contains one, so the gate has no false negative — and a steered request
  now scans once (presence) and splices once (`spliceWithoutProvider`),
  instead of scanning twice and splicing a third time.
- Already fixed at the previous head and re-confirmed here: the
  capacity-adapter gate at all six augmentation sites, the token-level
  parse, the node-prefix error fail-closed, the resolved primary member,
  the combo-loop order reapplication, and the Responses-lane routing and
  strip test.