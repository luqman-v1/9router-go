### ✨ FEATURE: `provider.require_parameters` — route only to models that can serve the request

- A request can now require that every candidate actually supports the
  parameters it carries. Pass `"provider": {"require_parameters": true}` in
  the body of `/chat/completions`, `/messages` or `/responses` alongside a
  `tools` array or media in the trailing user turn, the OpenRouter contract
  this gateway's provider object already follows.
- **Without it, a candidate can be dispatched a parameter it does not
  support**, and the failure lands on the client as a provider 400 or as a
  field silently dropped in translation. With it, the requirement is read
  off the body — the tools declared, the modalities in the trailing turn —
  and every candidate whose declared capabilities do not cover them is
  removed from the set before dispatch.
- **The requirement set is the one the capacity adapter already computes,
  answered by the same satisfaction check.** One capability question, one
  answer, in the gateway: no second table, no separate judgement that can
  drift from the adapter's.
- **The detected set is what gets required, not the whole capability
  catalogue.** A text-only request requires nothing and passes every
  candidate, so arming the field on a request with nothing to require costs
  nothing beyond its cache-key bytes.
- **A candidate the capability table cannot answer for does not satisfy.**
  A bare entry with no model part carries no capability of its own, exactly
  as the capacity adapter already treats it — the same fail-closed shape
  `max_price` uses for an unpriced model.
- **A single-model request whose model lacks a parameter fails 400 naming
  the parameter**, rather than being dispatched something it will reject.
- **It covers every candidate path**, because it runs inside the same filter
  `ignore` and `max_price` run in: combo members, the capacity-adapter pool,
  and fallback combos' freshly flattened members after the primary combo
  exhausts. An unsupporting provider cannot become reachable through any of
  them.
- **It is part of both cache keys, together with the requirement set it
  filtered on.** Two requests that differ only in what they sent must not
  share a cached answer, because they can be served by different providers.
- **Absent it defaults off, and the off state costs nothing**: the body is
  decoded for capabilities only when the field is `true`, so a request
  without the steer walks exactly the path it always did.
- `docs/provider-preferences.md` documents the field and the semantics
  above; `require_parameters` moves out of the "Not in v1" list it had sat
  in, with the remaining deferred fields (`sort`, `zdr`, `quantizations`,
  `data_collection`) unchanged.

Verification: `go test ./internal/handlers/chat/` — table-driven cover of the
parse (arms on its own, carries the detected capability set, defaults off and
reads nothing when off), the candidate filter (drops the member without the
declared tools, keeps only the member that can serve the modality, an armed
requirement with nothing detected passes every member, composes with
`max_price` so a candidate must satisfy both, an unsatisfiable requirement is
an error), the single-model gate (rejects the model lacking the parameter,
permits the model that has it, an armed-but-empty requirement still permits),
and `canonical()` proving an armed requirement reaches both cache keys with
its requirement set while a steer without it changes nothing.
`go test -tags=integration ./internal/integration/` — four cases through the
production router (`app.ProvideRouter`, real SQLite, fake upstreams): the
unsupporting combo member is removed rather than demoted, so a request whose
supporting member fails is not served by a model that cannot answer it,
a single model that declares no tools is a 400 naming `tools` with no upstream
call, the same request on a model that declares tools is served, and the same
request with the steer absent and with the field explicitly `false` both
reach the member that lacks the parameter exactly as before.

The before/after split on a pristine `origin/main` worktree: the two
new-behaviour cases fail there and the two control cases pass — which is the
split that makes the controls controls rather than recordings of whatever the
branch happens to do.

```
$ go test -tags=integration -count=1 -run 'TestRequireParameters' ./internal/integration/ -v   # on origin/main
=== RUN   TestRequireParametersRemovesTheCombosUnsupportedMember
--- FAIL: TestRequireParametersRemovesTheCombosUnsupportedMember (6.11s)
    provider_require_parameters_test.go:67: steered request was served (200) — the unsupporting member was demoted, not removed
=== RUN   TestRequireParametersRejectsAnUnsupportedSingleModel
--- FAIL: TestRequireParametersRejectsAnUnsupportedSingleModel (0.09s)
    provider_require_parameters_test.go:86: POST /v1/chat/completions = 200, want 400
=== RUN   TestRequireParametersAcceptsASupportingSingleModel      <- control
--- PASS: TestRequireParametersAcceptsASupportingSingleModel (0.08s)
=== RUN   TestRequireParametersAbsentLeavesTheRequestAlone        <- control
--- PASS: TestRequireParametersAbsentLeavesTheRequestAlone (0.09s)
FAIL
```

On the base tree the unit file does not compile —
`provider_prefs_test.go:143:11: got.RequireParameters undefined (type
providerPreferences has no field or method "RequireParameters")` — which is
the same split at the unit level.

One thing worth a reviewer's attention, since it shapes what the tests assert:
`ReorderByCapabilities` already *demotes* a combo member that lacks a required
capability, so on `origin/main` a tools-carrying request already tries the
tool-capable member first. The observable this PR adds is **removal** — the
unsupporting member is not merely ranked last, it is not reachable as a
fallback — and the combo case is built to prove exactly that: its supporting
member fails, and the steered request has nowhere to go while the unsteered
one is served by the fallback. Full `go test ./...`, `go vet ./...` and all
six `CROSS_TARGETS` pairs build with `CGO_ENABLED=0`.