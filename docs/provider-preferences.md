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

## Not in v1

`sort` (price / throughput / latency), `zdr`, `max_price` and
`data_collection` are deliberately out: the combo strategies and the
breaker/health stacks already own load selection here, and those fields
would duplicate them without adding a decision the operator cannot already
configure. The parse is fail-open — an object carrying only those fields
changes nothing today — so adding them later is additive.

## Provenance

Contract follows OpenRouter's provider preferences object
(`provider.order` / `only` / `ignore` / `allow_fallbacks`), the shape
clients of multi-provider routers already speak. Implementation is native
Go: no upstream parity claim is made for it.