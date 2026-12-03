### docs(a2a): design the A2A endpoint surface

Issue #1624 asked for an A2A (Agent2Agent) protocol endpoint and was filed as a
design sketch. This lands the design as `docs/a2a-endpoint-rfc.md`: the agent card
(`/.well-known/agent.json`, one skill per model the calling key may use), the four
v0.3 JSON-RPC methods (`message/send`, `message/stream`, `tasks/get`,
`tasks/cancel`), the message/artifact mapping onto the existing
`/v1/chat/completions` and `/v1/messages` lanes through a synthetic request, auth
through the existing API-key group with no new credential path, and the error
mapping onto the `errclass` taxonomy and the `handlerutil` error envelope.

Every A2A turn is one existing dispatch — the same in-process pattern the
dashboard playground and the Gemini v1beta surface already use — so no second
routing path, no `/v1/*` contract change, no schema change and no dashboard
change. v1 keeps tasks in a bounded in-memory registry; the document states the
AGENTS.md §4.H dual-engine obligation explicitly for the case where the owner
chooses durable tasks.

Not upstream parity: `decolua/9router` has no A2A implementation, so there is
nothing to port and no TypeScript to transliterate. OmniRoute is a secondary
reference only. Six scope decisions (public vs keyed agent card, skills
granularity, durable tasks, non-text parts, roadmap listing, non-blocking mode)
are escalated to the owner in §13.