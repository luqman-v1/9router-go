### OpenCode free lane executes hosted web tools instead of failing

- A Chat client that declared a server-side tool (`{"type":"web_search"}`) had it forwarded to the free lane. The provider ran the search itself and its own adapter failed the turn mid-stream with `Unsupported Responses output item: web_search_call`.
- Declared hosted web tools are now replaced by gateway-executed functions (`web_search`, `web_fetch`). When the model calls one, the gateway runs it through its own `/v1/search` or `/v1/web/fetch` lane, feeds the result back as a tool message, and returns the grounded answer — so search actually works on the lane that cannot carry hosted items.
- Lanes that share the shaping without the loop (`opencode-zen`, `opencode-go` free ids, and the Responses lane) still drop hosted declarations, so no turn dies on the unserialisable item; function declarations and client-owned tool calls are untouched.
- The turn is buffered only when a hosted web tool was requested, until the model answers or calls the tool; ordinary turns keep the existing single-shot streaming path.
