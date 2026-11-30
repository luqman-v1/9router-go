# Request-level provider preferences

A client can steer which providers serve one request, without the operator
touching a combo. Pass a `provider` object in the request body on the chat,
messages and responses lanes:

```json
{
  "model": "my-combo",
  "messages": [{"role": "user", "content": "hello"}],
  "provider": {
    "order": ["groq", "deepseek"],
    "ignore": ["antigravity"],
    "allow_fallbacks": false
  }
}
```

| Field | Effect |
|---|---|
| `order` | Try these providers first, in this sequence. Members outside the list keep their relative order behind the listed ones. |
| `only` | Restrict candidates to these providers. Nothing else may serve the request. |
| `ignore` | Exclude these providers. |
| `allow_fallbacks` | Default `true`. Set `false` to turn `order` into a hard allowlist — no provider outside it may serve the request. |
| `max_price` | A hard price ceiling, in USD per million tokens, per axis. A candidate over the cap is dropped, exactly as `ignore` drops one. Optional; both axes are optional inside it. |
| `require_parameters` | Drop candidates that cannot serve every parameter the request carries. Default `false`. |
| `sort` | Rank the members `order` left unpinned by one measured metric: `price`, `latency` or `throughput`. A ranking, never a filter. Default none. |

## Semantics

- **Combo requests** filter and reorder the combo's member list. A removed
  member is never attempted: an `ignore`d upstream receives no request at
  all, not a failed attempt followed by a fallback.
- **Single-model requests** are rejected with `400` when the one provider
  they resolve to is excluded. A client that asked to avoid a provider
  must never be served by it silently.
- **Empty survivor sets are an error**, not a silent fall-through to the
  unfiltered list.
- The object is a 9router-go routing hint and is stripped from the body
  before it is forwarded upstream, so a strict provider never sees the
  field. It never reaches translation or usage accounting either.
- The steer is part of both cache keys (semantic and exact-prompt), in
  canonical form. A request steered away from a provider can therefore never
  be answered by that provider's stored response, while an identical repeat
  of the same steer still hits.
- An absent object costs nothing: the field is only parsed when the body
  actually carries one.
- The steer applies to the capacity-adapter pool too: a pool model injected
  because no member could serve the request's modality still faces the
  same filter, so an excluded provider cannot be reached through it.
- The steer applies to fallback combos too: a fallback combo's members are
  filtered the same way before its recursion, so an excluded provider
  cannot be reached after the primary combo fails.
- On a combo, the request's `order` is reapplied after the operator's own
  routing strategy has ranked the members — the client's steer is the
  highest-priority ordering rule.

## `max_price` — a hard price ceiling

```json
{
  "model": "my-combo",
  "messages": [{"role": "user", "content": "hello"}],
  "provider": {
    "order": ["groq"],
    "max_price": { "prompt": 1, "completion": 2 }
  }
}
```

The cap is a **removal rule, not a ranking**: a member whose list price is
over the ceiling never receives a request at all, exactly as `ignore` removes
one. It never reorders the survivors and never substitutes a cheaper model
that is not in the combo.

- **Both axes are optional.** `{"prompt": 1}` caps input only and says
  nothing about output; `{"completion": 2}` caps output only.
- **The boundary is inclusive.** A model priced exactly at the cap survives.
- **A model the gateway cannot price is refused.** The ceiling is a promise
  the client relies on, so it cannot be checked on a model with no price row
  — that candidate is dropped. (OpenRouter documents the same behaviour:
  `max_price` "will prevent your request from running if the price is not
  available".) Free models price at zero and always pass.
- **A ceiling every candidate fails is a 400**, naming the cap, never a
  silent route to the cheapest provider available.
- **It applies on a single-model request too.** The one model the request
  resolves to is checked against the ceiling before it is dispatched.
- **On a combo it applies to the fallback combos' members as well**, for the
  same reason `ignore` does: an expensive provider must not become reachable
  after the primary combo fails.
- **It is part of both cache keys.** A cached answer to an uncapped request
  is never served to a request that capped its spend.
- **An empty object arms nothing.** `{"max_price":{}}` leaves the request on
  exactly its historical path, and a malformed `max_price` is dropped — the
  ceiling arms nothing — while the remaining preferences still apply, rather
  than failing the request.

## `require_parameters` — only models that can serve what you sent

```json
{
  "model": "my-combo",
  "messages": [{"role": "user", "content": "hello"}],
  "tools": [{"type": "function", "function": {"name": "lookup", "parameters": {"type": "object"}}}],
  "provider": { "require_parameters": true }
}
```

A request that sends `tools` and an image is asking for two capabilities at
once. Without this field, a candidate can be dispatched a parameter it does
not support, and the failure lands on the client as a provider 400 or as a
field silently dropped on the way through.

With it, the gateway reads the parameters off the request body — the tools
declared, the modalities in the trailing user turn — and removes every
candidate whose declared capabilities do not cover them. The requirement set
is the one the capacity adapter already computes, answered by the same
satisfaction check, so one capability question has one answer in the
gateway.

- **A tool is a tool on every wire shape**: the OpenAI wrapper
  (`{"type":"function","function":{...}}`), Gemini's `functionDeclarations`,
  and the native Anthropic Messages shape
  (`{"name":"lookup","input_schema":{...}}`) Claude Code sends on
  `/v1/messages` all arm the same requirement.
- **The detected set is what gets required**, not every capability in
  catalogue: a text-only request requires nothing and passes every candidate.
  A request that arms the field and sends nothing to require pays nothing
  but its cache-key bytes.
- **A candidate the capability table cannot answer for does not satisfy.**
  A bare entry with no model part carries no capability of its own, exactly
  as the capacity adapter already treats it.
- **A single-model request whose model lacks a parameter fails 400** naming
  the parameter, rather than being dispatched something it will reject.
- **It covers every candidate path**, because it runs inside the same filter
  `ignore` and `max_price` run in: combo members, the capacity-adapter pool,
  and fallback combos' freshly flattened members after the primary
  exhausts.
- **It is part of both cache keys**, together with the requirement set it
  filtered on. Two requests that differ only in what they sent must not share
  a cached answer, because they can be served by different providers.
- **Absent it defaults off**, and reading the requirement set is what the
  off state costs nothing for: the capabilities are only read when the field
  is `true`.

## What `only` / `ignore` / `order` match

Provider ids as the gateway spells them: `deepseek`, `groq`, `openai`,
`anthropic`, and the alias spellings (`oa` → `openai`) — a steer token
matches both its literal spelling and its alias. A combo member on a custom
provider node (`myprefix/model`) matches by that node's id and by its
prefix; a single-model request on a node matches the same way, even though
it resolves to the node's id before the check runs. A prefix that is also a
registry alias (`oa` with an OpenAI node behind it) is matched literally:
the node is not the registry provider, and a steer naming `openai` does not
exclude it.

## `sort` — rank what `order` left unpinned

```json
{
  "model": "my-combo",
  "messages": [{"role": "user", "content": "hello"}],
  "provider": { "sort": "price" }
}
```

`order` pins a provider sequence the client must know in advance. `sort`
instead ranks the combo's members by one measurement the gateway already
takes, so a latency-sensitive interactive request and a price-sensitive
batch request can each ask for what they need without the operator
touching the combo's strategy.

| Metric | Ranked by | Source |
|---|---|---|
| `price` | blended list rate (mean of the prompt and completion per-1M rates), cheapest first | the in-memory pricing table — no database read |
| `latency` | mean `latency.total` over the retained request-details ring, lowest first | `GetModelLatency`, the fold the node-health table uses |
| `throughput` | measured tokens per second over a trailing 24h window, highest first | `GetModelTPSSince`, buffered-flush damped |

- **Ranking only.** `sort` never removes a candidate: a member with no measurement for the metric ranks after every measured one, still eligible, never dropped. Filtering is what `max_price`, `ignore` and `only` are for.
- **`order` still wins.** A member `order` pinned first keeps its first place even when the metric would rank it last; `sort` ranks only the unpinned tail, stably. Two equal-rank entries keep the order the operator's strategy gave them, so the client's ranking never shuffles a combo beyond the ranking.
- **An unknown value is inert.** A misspelled metric reads exactly like an absent one — the request keeps its historical path, never a 400.
- **Latency and throughput are TTL-cached.** One fold of the ring per minute per process, shared by every steered request; a price-ranked request reads no database at all. A cold router (or a failed fold) sorts nothing: the request degrades to the strategy's order.
- **It applies on a combo**, through the same `reorder` hook `order` already uses — so it inherits the same coverage: combo members after the operator's strategy, re-applied after the capability float, and the single-model path, where there is nothing to rank.
- **It is part of both cache keys.** A `sort: "price"` request and a `sort: "latency"` request never share a cached answer: they can be served by different providers.
- The object is stripped from the body before forwarding, exactly as every other steer.

## Not in v1

`zdr`, `quantizations` and `data_collection` are deliberately out: they
describe provider-side policies the gateway holds no metadata for, and
porting them would mean inventing a per-provider policy table this repo
does not have. `sort` was reserved here and is now implemented — it
ranks on measurements the gateway already takes. The parse is still
fail-open for unknown fields, so adding fields later stays additive.

## Provenance

Contract follows OpenRouter's provider preferences object
(`provider.order` / `only` / `ignore` / `allow_fallbacks`), the shape
clients of multi-provider routers already speak. Implementation is native
Go: no upstream parity claim is made for it.