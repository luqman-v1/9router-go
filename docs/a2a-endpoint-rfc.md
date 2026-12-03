# A2A (Agent2Agent) Endpoint Design

**Date:** 2026-12-03
**Status:** Proposed — design for owner approval, no code written
**Scope:** one new agent-facing surface on 9router-go: `GET /.well-known/agent.json` and
`POST /a2a` (JSON-RPC 2.0, v0.3 method names, SSE for the streaming method), mapped onto the
chat lanes this gateway already serves.

---

## 1. Goal

A2A is how agent frameworks (Google ADK, LangGraph) discover a sibling agent and hand it a
turn. This gateway wants to be discoverable that way without becoming a second
implementation of anything: every A2A turn resolves to exactly one existing
`/v1/chat/completions` (or `/v1/messages`) dispatch, and the answer is repackaged on the way
back out.

Non-negotiable framing: **this is not upstream parity.** Issue #1624 named OmniRoute as the
reference, but the maintainer triage established that upstream `decolua/9router` has no A2A
implementation at all, so there is nothing to port and no behavioural spec to match.
OmniRoute is a secondary reference under AGENTS.md §1 — the contract shape may be borrowed,
the TypeScript may not (AGENTS.md §1, OmniRoute protocol rule 2). Nothing in this document
claims parity, and nothing here belongs on the parity page or in `ROADMAP.md`.

## 2. Problem

Today an agent framework can only talk to this gateway as an OpenAI-shaped HTTP client. There
is no card that says what this endpoint is, no task/message envelope, and no streaming event
model an orchestrator can subscribe to. Every client therefore re-invents the same adapter
around `/v1/chat/completions`.

The gap is real but the shape is a decision, not a port — which is why this document is the
deliverable.

## 3. Decisions taken

| # | Decision | Choice |
|:--|:--|:--|
| 1 | Deliverable | Design document only. No Go, no routes, no schema, no web change in this PR. |
| 2 | Method set | The four the issue names, spelled v0.3: `message/send`, `message/stream`, `tasks/get`, `tasks/cancel`. Push-notification config methods and `agent/authenticatedExtendedCard` are out of scope. |
| 3 | One turn = one existing dispatch | An A2A message becomes a **synthetic request** through `ChatHandler.HandleChatCompletions` / `HandleMessages`, the same in-process pattern `internal/handlers/dashboard/playground.go` and `internal/handlers/chat/gemini_v1beta.go` already use. No second routing path, no parallel dispatcher. |
| 4 | Auth | Mount `/a2a` inside the existing `RequireApiKey` group (`internal/handlers/router.go:892-934`). No new credential path, no A2A token, no OAuth. |
| 5 | Card auth | `/.well-known/agent.json` sits behind the same key as `/a2a` in this design, because every other engine surface here does. Whether a public, catalog-free card is added is open question Q1. |
| 6 | Task state | v1 keeps tasks in a bounded in-memory registry (size + TTL, per AGENTS.md §4.G). No table, therefore no schema change and no AGENTS.md §4.H work in this PR. Durable tasks are open question Q3. |
| 7 | Error vocabulary | One function maps the gateway's existing typed classes onto JSON-RPC codes (§8). No new error taxonomy is invented for A2A. |
| 8 | Part kinds | v1 carries text and tool calls. Images, files and other binary parts are a typed error, not a silent drop (§6.3). |

## 4. Agent card discovery

`GET /.well-known/agent.json` → `200 application/json`, deterministic key order
(`json.Deterministic(true)`, the convention `internal/handlerutil/response.go` uses so the
same card always renders byte-identical).

```json
{
  "name": "9router-go",
  "description": "One gateway, 120+ providers: chat, messages, embeddings, media.",
  "url": "https://gateway.example.com/a2a",
  "version": "1.9.10",
  "protocolVersion": "0.3",
  "preferredTransport": "JSONRPC",
  "capabilities": { "streaming": true, "pushNotifications": false, "stateTransitionHistory": false },
  "defaultInputModes": ["text"],
  "defaultOutputModes": ["text"],
  "defaultModel": "auto",
  "skills": [
    {
      "id": "auto",
      "name": "auto",
      "description": "The gateway's default routing combo.",
      "tags": ["chat", "messages"],
      "examples": ["Summarise this thread in three bullets."]
    }
  ]
}
```

Rules for the card:

- **`skills` is the catalog this gateway already publishes.** One skill per model id or combo
  name the calling key may use — the same set `ChatHandler.HandleModels`
  (`internal/handlers/chat/chat.go:853`) returns after `filterModelsByAccess`, so a key's card
  and its `/v1/models` can never disagree. `tags` come from the capability data
  `/v1/models/info` already derives (`context_window`, `max_output_tokens`, modality flags).
- **No catalog is leaked to an unauthenticated caller** — which is the direct consequence of
  decision 5 and the reason Q1 matters.
- **`url` is absolute.** Derived from the request, because the gateway is routinely reached
  through a tunnel or Tailscale (`internal/handlers/dashboard/tunnel.go`). An
  `X-Forwarded-Host`/`-Proto` trust boundary is a named implementation detail, not something
  to discover later.
- **`version`** comes from the same source `HandleVersion` reads, so the card never reports a
  build the binary is not.
- The card is a read of existing state. It performs no model resolution, no upstream call and
  no database write.

## 5. JSON-RPC method contract

One endpoint, `POST /a2a`. `Content-Type: application/json`. JSON-RPC 2.0 envelope:
`{"jsonrpc":"2.0","id":<client-chosen>,"method":…,"params":{…}}`. Batch requests are rejected
with `-32600` — one turn, one request, so accounting stays per-turn.

| Method | Params | Result |
|:--|:--|:--|
| `message/send` | `message` (Message), `configuration?`, `metadata?` | `Task` with `status.state` in `completed`/`failed` |
| `message/stream` | `message`, `configuration?` | SSE stream of JSON-RPC responses whose `result` is `Task`, `TaskStatusUpdateEvent` or `TaskArtifactUpdateEvent` |
| `tasks/get` | `id` (string), `historyLength?` | `Task`, or `-32001 TaskNotFound` |
| `tasks/cancel` | `id` | `Task` with `status.state: "canceled"`, or `-32004 TaskNotCancelable` |

- `message/send` returns the **same shape as the last `message/stream` event**: a completed
  `Task` carrying `artifacts`. A client therefore parses one response shape in both modes.
- **Task ids are minted by the gateway** (`task-<request-id>`), never by the client. The
  request id already exists — `internal/middleware/request_id.go` — so a task id is traceable
  in the logs the operator already reads.
- `message.metadata` carries the model: `metadata.model` = a skill id from the card. Absent →
  the card's `defaultModel`. The gateway never picks a model implicitly, because the engine
  lane requires one and a silent default is a silent spend.
- `message.contextId` maps onto the existing session plumbing (`handlerutil.WithSessionID`,
  `internal/handlers/chat/chat.go:107`) so session affinity and prompt caching behave exactly
  as they do for an OpenAI client. It is not a new store and not a new context key.

## 6. Mapping onto the existing chat surface

### 6.1 Request translation (A2A → Chat Completions)

| A2A | OpenAI `/v1/chat/completions` |
|:--|:--|
| `message.parts[]` with `kind:"text"` | concatenated in order into `messages[-1].content` (string) |
| `message.role:"user"` / `"agent"` | `role:"user"` / `role:"assistant"` |
| `message.messageId` | echoed in the response `Task` metadata; not forwarded upstream |
| `message.contextId` | session id on the request context (see §5) |
| `metadata.model` | `model` |
| `metadata.provider` | the request-level provider steer the gateway already parses (`takeProviderPreferences`), so an A2A client gets combo ordering and `ignore` for free |
| `configuration.blocking` | `stream` on the synthetic body (`false` → non-streaming) |
| first message with `role:"agent"` | `-32602 invalid params`: the OpenAI lane has no assistant-first turn |

A2A has no system prompt. An operator who needs one sets it on the model/combo side; adding a
system-part kind is not part of this surface.

### 6.2 Response translation (Chat Completions → A2A)

- `choices[0].message.content` → one `Artifact` with `parts:[{"kind":"text","text":…}]`.
- `choices[0].message.tool_calls` → one `DataPart` (`{"kind":"data","data":{"tool_calls":[…]}}`)
  carrying the array verbatim. The framework then owns the tool round trip; the gateway does
  not pretend A2A v0.3 has a tool-call part kind.
- `finish_reason` → task state: `stop` and `length` → `completed`; `tool_calls` → `completed`
  (with the DataPart artifact); `content_filter` → `failed`, with the partial text preserved
  in the artifact so a client can still see what came back.
- Usage: `usage` rides the `Task.metadata`. It is the same object the OpenAI lane already
  returns, not a recomputation.

### 6.3 The Messages lane

`metadata.model` may name a Messages-only model. The handler then builds the Claude-shaped
body instead — `messages[]` with `role`/`content` strings, `model`, `stream` — and reads
`content[0].text` back into the TextPart. The choice is the same wire-format decision
`internal/handlers/chat/chat.go:388` already makes (`claudeNative`, `ServesMessagesEndpoint`),
so an A2A client gets no new branch semantics, just a second body shape.

### 6.4 Streaming translation

`message/stream` runs the identical synthetic request with `stream:true` and translates each
OpenAI SSE chunk:

1. first chunk → `TaskStatusUpdateEvent` with `status.state:"working"`;
2. each content delta → `TaskArtifactUpdateEvent`, `append:true`;
3. chunk carrying `finish_reason` → `TaskArtifactUpdateEvent` with `lastChunk:true`, then
   `TaskStatusUpdateEvent` with the final state;
4. a lane error mid-stream → a JSON-RPC error object on the next frame, then close.

Every frame is a complete JSON-RPC response object with the request's own `id`, so a client
that speaks JSON-RPC needs no A2A-specific frame parser. The SSE writer forwards
`http.Flusher` the way `internal/handlers/chat/response_writer.go:44` does; no new streaming
primitive is introduced.

## 7. Auth

- `/a2a` and `/.well-known/agent.json` are registered inside the `RequireApiKey` group, so
  `Authorization: Bearer <key>` or `?key=<key>` is the whole contract
  (`internal/middleware/auth.go:25`).
- Because the route sits in that group, the per-key **model allowlist, RPM/TPM/concurrency
  limits, budget ceiling and guardrails** apply to an A2A turn exactly as they apply to
  `/v1/chat/completions` — same middleware, same order (key → limiter → guardrails →
  handler). The synthetic request additionally carries the key on the context the way
  `playground.go` does (`middleware.ApiKeyContextKey`), so usage rows attribute the spend to
  the calling key.
- There is no A2A-specific credential, no agent bearer token and no signed card. An operator
  who wants to expose A2A publicly mints a restricted key — the mechanism already exists
  (`/api/keys`, per-key model policy and budget).

## 8. Error mapping onto the repo's typed classes

The gateway's typed vocabulary already exists in two places: `internal/errclass` (`Kind`:
`auth`, `rate_limit`, `quota_exhausted`, `upstream`, `timeout`, `bad_request`,
`context_window`, `content_filter`, `model_unavailable`) and the wire envelope
`handlerutil.WriteJSONError*` (`errorTypes` in `internal/handlerutil/response.go:22-39`).
The A2A surface emits JSON-RPC errors derived from those two by **one** function,
`a2aErrorFrom(status, errType, errCode)` — never a per-method invention.

| Condition | Code | `data` |
|:--|:--|:--|
| missing/invalid key | `-32000 Unauthenticated` | — (the middleware answers first) |
| malformed JSON / non-object / batch | `-32700` / `-32600` | — |
| unknown method | `-32601` | `{"method":"…"}` |
| bad params (missing `message`, agent-first, empty model) | `-32602` | OpenAI `code` (`bad_request`) |
| unknown or evicted task id | `-32001 TaskNotFound` | — |
| task already terminal | `-32004 TaskNotCancelable` | current `status.state` |
| v1-unsupported request (push config, non-text part, non-blocking mode) | `-32003 UnsupportedOperation` | the reason string |
| upstream / lane failure | `-32005` | `{"kind":<errclass.Kind>,"type":<errorTypes.errType>,"code":<errorTypes.errCode>}` |

`-32005` is deliberately one code with the classification inside `data`, because the
`errclass.Kind` is what the routing and observability layers already bucket on, and a client
retries a `rate_limit` differently from a `context_window`. Note the honest caveat: `errclass`
is currently wired to nothing in the request path (the package doc says the call sites are
deferred), so v1 populates `data.kind` when a classification is available and leaves it absent
otherwise — the mapping must not block on that wiring. Error prose never carries upstream
internals, and no handler panics (AGENTS.md §4.E).

## 9. Persistence

**v1 stores nothing in the database.** Tasks live in a bounded registry: a fixed entry cap
plus a TTL, evicting oldest-first, because an unbounded map keyed by a client-supplied task id
is a memory leak with a schedule (AGENTS.md §4.G). No table, no column, no index, no
migration — so AGENTS.md §4.H does not apply to this PR.

**If the owner chooses durable tasks, AGENTS.md §4.H applies in full and is a blocker, not a
follow-up.** Stated explicitly so it cannot be discovered later:

- a new table must land on **both engines in the same PR** — SQLite in `coreSchema()` /
  `keiRouterTables` (`internal/db/schema.go`) and PostgreSQL in `postgresTables`
  (`internal/db/schema_postgres.go`);
- a parity test comparing table and column names (case-insensitive) must fail on drift, and
  `portable_sql_test.go` is not a substitute;
- types map explicitly (`INTEGER PRIMARY KEY AUTOINCREMENT` → `BIGINT GENERATED ALWAYS AS
  IDENTITY`, 0/1 ints → `BOOLEAN`, `BLOB` → `BYTEA`, timestamps stay `TEXT`);
- queries stay engine-neutral (`?` placeholders, rebinding done centrally), SQLite-only JSON
  functions need a same-named PG shim or an engine guard;
- any PR touching `internal/db` must pass a PG16 smoke job — green SQLite CI is not evidence
  for the PG path.

## 10. Compatibility statement

- **No `/v1/*` contract change.** No field added to a Chat Completions, Messages, Responses,
  Embeddings or Models request or response. The A2A handler only *builds* requests for them.
- **No schema change.** No migration, no `internal/db` or `internal/dbmigrate` touch, so no
  PG smoke requirement.
- **Dashboard: net-new endpoint only.** No `/api/*` route, no SPA change, no e2e test, no
  design-token work.
- **New routes:** `GET /.well-known/agent.json`, `POST /a2a`, plus the `/v1/a2a` spelling
  registered the way every engine route is dual-registered
  (`internal/handlers/router.go:198-205`), because `RequestLogger` strips a leading `/v1/`
  and the duplicate registration keeps the documented path reachable on routers that do not
  mount that middleware.
- **Breaking changes:** none. Nothing served today changes behaviour, path or auth.
- **Not upstream parity:** `decolua/9router` has no A2A surface; there is no source to port
  and no TypeScript to transliterate. This design is a new contract for this repository.

## 11. Security and resource notes

- The card and the RPC endpoint carry the same auth as the rest of the engine surface, so a probe cannot enumerate the catalog without a key.
- Synthetic bodies are bounded by the request-size middleware the chat lane uses; the handler reads the body once and decodes into typed structs (AGENTS.md §4.C).
- One A2A turn is one dispatch: quota, rate limit and budget are charged once, so the new surface cannot be used to spend around the limiter.
- Streaming state is per-request and dies with the request. The task registry is capped (§9).

## 12. Out of scope (named, so it is not assumed)

Push notifications and webhooks, non-blocking `message/send`, image and file parts, multi-turn
task history beyond the bounded registry, `tasks/resubscribe`,
`agent/authenticatedExtendedCard`, a dashboard card, A2A client libraries, and any claim on the
parity page.

## 13. Open questions for the owner

1. **Card auth (Q1).** This design puts the card behind the API key, matching this repo's
   posture (only `/health` and `/version` are public). The A2A ecosystem convention — and
   what ADK/LangGraph clients expect — is an unauthenticated card. Add a public,
   catalog-free card at the same path, or keep it keyed?
2. **Skills granularity (Q2).** One skill per model id can be thousands of rows on a
   120-provider registry. Per service kind (`/v1/models/{kind}`) is shorter and loses the
   model name. Which?
3. **Task persistence (Q3).** Bounded in-memory registry (this design) or a durable task
   table, which pulls in the full AGENTS.md §4.H dual-engine obligation and a PG smoke job?
4. **Part kinds (Q4).** Text plus tool-call DataParts only (this design), or do image/file
   parts need to be in the first implementation?
5. **ROADMAP.** Should an approved A2A surface be listed in `ROADMAP.md` once implemented,
   given the triage note said it is not listed today?
6. **Non-blocking mode.** `message/send` with `configuration.blocking:false` returns
   `-32003` today. Is there a real client that needs it before the push path exists?

## 14. Verification plan for the implementation PR

This PR is documentation, so its own verification is that the doc is the deliverable and
nothing else moved: no `CHANGELOG.md` edit (AGENTS.md §7.6), no code, no route, no schema. The
implementation PR that follows must prove:

1. the new route answers on a **booted** `SetupServerRouter`, not only in a `SetupRoutes`
  unit test — the house trap that has nearly shipped twice;
2. an A2A turn reaches the provider with the byte-identical body the OpenAI lane would have
   sent (assert the forwarded wire body, not the handler's return);
3. the new tests fail on a pristine `origin/main` worktree, proving they pin new behaviour;
4. per-key model policy, rate limit and budget all fire on the A2A path (one test each);
5. the error table in §8, one row per condition, with `data.kind` asserted where present;
6. `go vet` clean and every `CROSS_TARGETS` pair builds with cgo off — unchanged from today,
   because nothing portable changes.
