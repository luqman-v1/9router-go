### 🐛 FIX: `provider.require_parameters` — one cache key per request, and Anthropic-shaped tools detected

- **A multi-capability request now renders one canonical cache key on every
  parse.** The requirement set is a map and `encoding/json/v2` does not sort
  map keys, so a body carrying both `tools` and an image landed on two
  different semantic/prompt-cache and request-resolution keys across
  identical repeats (37 of 40 parses took one spelling, 3 the other). The
  set now marshals as the sorted capability list the filter already consumes,
  and the error message naming a model's missing parameter reads that same
  order. Steer-less requests keep their historical keys: a steer that arms
  no filter still renders nil.
- **`/v1/messages` with the native Anthropic tool shape is no longer
  silently unfiltered.** The capability detector only recognised an
  OpenAI-wrapped tool or Gemini's `functionDeclarations`, so a
  Claude-Code-shaped `{"name":"lookup","input_schema":{...}}` array armed
  nothing — a client that sent `require_parameters: true` on that surface
  passed every candidate. The detector now also matches a tool that carries
  a `name` or an `input_schema`, which covers Anthropic custom tools and
  server tools (`{"type":"web_search_20250305","name":"web_search"}`).
- `docs/provider-preferences.md` names the three tool spellings that arm
  the requirement, so the documented scope matches what the gateway does.
- Housekeeping: the `provider.require_parameters` fragment is renamed from
  the issue number (`1610`) to the PR number (`1611`) it shipped under, so
  the assembler files it in PR order (fixes #1616).

Verification: `go test ./internal/handlers/chat/` — the repeated-parse
canonical-key test (40 parses of one multi-capability body, one key) fails
on `origin/main` with two distinct keys; the Anthropic-shape detector
subtests fail there with `tools` unarmed; both pass here.
`go test -tags=integration ./internal/integration/` — a routed
`/v1/messages` control case: an unsupported model is a 400 naming `tools`
with zero upstream calls (served 200 on `origin/main`), and a model that
declares tools is still served. Full `go test ./...`, `go vet ./...` and
all six `CROSS_TARGETS` pairs build with `CGO_ENABLED=0`.