---
title: API
order: 4
section: Getting Started
since: 1.9.14
---

# API

9router-go speaks the OpenAI, Claude, Gemini and Ollama dialects, and adds media,
batching, and a dashboard REST API. This page is the full surface, taken from the
route table.

## Authentication tiers

| Tier | Protects |
|---|---|
| Public | `/health`, `/version`, `/api/hello`, `/changelog`, OAuth callbacks, dashboard assets |
| Client API key (`Authorization: Bearer` / `X-API-Key`) | every `/v1/*` proxy route |
| Dashboard session / CLI token / API key | every `/api/*` dashboard route |
| Console-log session / CLI token | `/api/translator/console-logs*` (client API keys are rejected) |
| Admin session / CLI token | update, auto-update toggle, shutdown, `/debug/pprof/*` |

## Chat and models

```text
POST /v1/chat/completions       OpenAI Chat Completions
POST /messages                  Claude Messages
POST /messages/count_tokens     Claude token counting
POST /responses                 Responses API
POST /responses/compact         Compact a Responses conversation
POST /api/chat                  Ollama-compatible chat
GET  /v1beta/models             Gemini-native model list
POST /v1beta/models/{model}     Gemini-native GenerateContent
GET  /v1/models                 Model catalog
GET  /v1/models/{id}            One model's detail
GET  /v1/models/{kind}          Models by kind (llm, embedding, image, tts, stt, video)
GET  /api/models/catalog-sync   Catalog sync status
POST /api/models/catalog-sync   Trigger a catalog sync
```

`/v1/models/image` lists each provider's actual image models as
`{provider}/{model}` — that is the string `POST /v1/images/generations` resolves.
A bare provider id is not addressable (`400 could not resolve model: xai`), so a
listing of bare ids could not be fed back into the endpoint it advertised. A
provider that declares an image endpoint but ships no recognisable image entry
still gets one addressable model id rather than nothing. The other kinds
(`tts`, `stt`, `embedding`, `systemone`, `web`) keep their provider-level shape.

## Media

```text
POST /embeddings                 Embeddings
POST /images/generations         Text to image
POST /images/edits               Image editing
POST /audio/speech               Text to speech
POST /audio/music                Music generation
POST /audio/sound-generation     Sound effect generation
POST /audio/transcriptions       Speech to text
POST /audio/translations        Speech translation (also `/v1/audio/translations`)
GET  /audio/voices               Available voices
GET  /api/media-providers/tts/voices            TTS voices
GET  /api/media-providers/tts/{provider}/voices  Voices for one TTS provider
POST /videos/generations         Text to video
POST /videos/edits               Video editing
POST /videos/extensions          Video extension
GET  /videos/{id}                Video job status
POST /search                     Web search
POST /scrape                     Page scraping
POST /web/fetch                  Fetch a URL
POST /systemone                  System One
```
Audio translation resolves `whisper-1` when the client sends no model, and
shares combo fallback and the generic URL builder with the other media
endpoints. It is deliberately **not** wired into the Antigravity and ElevenLabs
STT lanes: those post to vendor transcription endpoints (`/v1/speech-to-text`,
Gemini `generateContent`) that transcribe rather than translate, and extending
them needs a per-vendor translate parameter (Deepgram's `translate=true`).

`POST /embeddings` forwards the client's `encoding_format` and `dimensions`
untouched. That matters for clients that ask for `base64`: dropping the field
would return float arrays to a caller parsing base64. NVIDIA's asymmetric
embedding models additionally get the `input_type` hint they require —
symmetric models (`nvclip`) and non-NVIDIA providers are left alone.

## Batching

```text
POST /v1/batches                  Create a batch
GET  /v1/batches                  List batches
GET  /v1/batches/{batch_id}       Batch status
POST /v1/batches/{batch_id}/cancel  Cancel a batch
```

The same four exist unprefixed under `/batches`.

## Dashboard REST

Grouped by the dashboard page that drives them.

### Connections and providers

```text
GET    /api/connections
POST   /api/connections
PUT    /api/connections/{id}
DELETE /api/connections/{id}
POST   /api/connections/{id}/test          Probe a connection
POST   /api/connections/{id}/reorder       Change rotation order
GET    /api/providers/{id}/models          Models on a provider
GET    /api/providers/{id}/export-keys     Export provider keys
DELETE /api/providers/{id}/models          Bulk model removal
GET    /api/providers/{id}/overrides       Per-provider header overrides
PUT    /api/providers/{id}/overrides
POST   /api/providers/validate             Validate an endpoint before saving
```

### Custom provider nodes

```text
GET    /api/provider-nodes
POST   /api/provider-nodes
PUT    /api/provider-nodes/{id}
DELETE /api/provider-nodes/{id}
POST   /api/provider-nodes/validate
PUT    /api/provider-nodes/{id}/limits        Capacity limits
POST   /api/provider-nodes/{id}/quota/reset   Lift a spent token quota
```

### Combos

```text
GET    /api/combos
POST   /api/combos
POST   /api/combos/auto-free          Build a free-tier chain
POST   /api/combos/auto-family        Build per-family chains
GET    /api/combos/presets            Cursor / Claude preset lists
POST   /api/combos/presets            Create from presets
PUT    /api/combos/{id}
DELETE /api/combos/{id}
POST   /api/combos/reconcile                  Apply every combo's smart rules
POST   /api/combos/{id}/smart/preview         Dry-run one combo's rules
POST   /api/combos/{id}/smart/load            Apply one combo's rules
```

### API keys, plans, and model access

```text
GET    /api/keys
POST   /api/keys
PUT    /api/keys/{id}
DELETE /api/keys/{id}
PUT    /api/keys/{id}/toggle
POST   /api/keys/{id}/rotate
POST   /api/keys/{id}/reset-quota
GET    /api/keys/{id}/budget          Per-period spend for one key
GET    /api/keys/{id}/models          Per-key model allowlist
PUT    /api/keys/{id}/models

GET    /api/plans
POST   /api/plans
GET    /api/plans/{id}
PUT    /api/plans/{id}
DELETE /api/plans/{id}
GET    /api/plans/{id}/keys           Keys inheriting a plan
```

### Models

```text
GET    /api/models/custom
POST   /api/models/custom
DELETE /api/models/custom/{key}
GET    /api/models/caps               Model capabilities and limits
GET    /api/models/meta
GET    /api/models/disabled
PUT    /api/models/disabled/{provider}
POST   /api/models/auto-disable
GET    /api/models/health
PUT    /api/models/health
GET    /api/models/alias
PUT    /api/models/alias
DELETE /api/models/alias
GET    /api/models/deprecations
POST   /api/models/sync
```

### Proxy pools

```text
GET    /api/proxy-pools
POST   /api/proxy-pools
PUT    /api/proxy-pools/{id}
DELETE /api/proxy-pools/{id}
POST   /api/proxy-pools/{id}/test
POST   /api/proxy-pools/vercel-deploy      Deploy a relay
POST   /api/proxy-pools/deno-deploy
POST   /api/proxy-pools/cloudflare-deploy
POST   /api/proxy-pools/netlify-deploy
```

### Usage, quota, and analytics

```text
GET /api/usage/stream                        Live usage SSE
GET /api/usage/stats
GET /api/usage/chart
GET /api/usage/dashboard
GET /api/usage/request-details
GET /api/usage/request-details/{id}
GET /api/usage/providers
GET /api/usage/{connectionId}
GET /api/usage/{connectionId}/reset-credits          Codex reset credits
POST /api/usage/{connectionId}/reset-credits/consume
GET /api/usage/{connectionId}/glm-reset-cards        GLM reset cards
POST /api/usage/{connectionId}/glm-reset-cards
GET /api/analytics/compression                      Token-saver analytics
```

`GET /api/usage/{connectionId}` answers from the header-quota cache first when
the upstream reported its quota on a forwarded response (issue #2137): the
response carries `"source": "response-headers"` and a `daily` quota row built
from `x-quota-*`-style headers. Providers opt in through their registry preset
(`megaseek` ships one) or a per-connection
`providerSpecificData.quotaHeaders` override, e.g.
`{"quotaHeaders": {"limit": "x-quota-limit", "used": "x-quota-used", "reset": "x-quota-reset"}}`.
When no fresh reading exists, the route falls back to the live per-provider
usage fetchers exactly as before.

### Cache

```text
GET    /api/cache
DELETE /api/cache
GET    /api/cache/entries
DELETE /api/cache/entries
POST   /api/cache/semantic/invalidate   Drop the semantic cache by filter
```

### Settings and maintenance

```text
GET    /api/settings
PUT    /api/settings
GET    /api/settings/database          Export the database
POST   /api/settings/database          Import a database
GET    /api/settings/database/stats
POST   /api/settings/database/prune
POST   /api/settings/database/prune-usage
POST   /api/settings/database/vacuum
POST   /api/settings/proxy-test
POST   /api/settings/logo              White-label logo upload
POST   /api/settings/currency/refresh  Refresh exchange rates
GET    /api/tokensaver/rtk/filters
POST   /api/tokensaver/rtk/test
POST   /api/tokensaver/caveman/test
```

### Tunnels

```text
GET  /api/tunnel/status
POST /api/tunnel/enable
POST /api/tunnel/disable
GET  /api/tunnel/tailscale-check
POST /api/tunnel/tailscale-enable
POST /api/tunnel/tailscale-disable
```

### Security

```text
GET    /api/vault/status
POST   /api/vault/rotate
GET    /api/guardrails/policies
POST   /api/guardrails/policies
PUT    /api/guardrails/policies/{id}
DELETE /api/guardrails/policies/{id}
GET    /api/guardrails/logs
GET    /api/metrics                     Prometheus
```

### OAuth

Import and exchange endpoints per provider. Kiro, Codex, Grok CLI, Freebuff,
Antigravity, Cline, PKCE, device-code, auth-code, Trae, Windsurf, Zed, Cursor,
Kimchi, GitLab PAT, iFlow cookie, and Xiaomi MiMo all have their own
authorize/exchange pair under `/api/oauth/{provider}/…`. Several providers add
bulk-import and auto-import variants.

### Console log

```text
GET    /api/translator/console-logs
DELETE /api/translator/console-logs
GET    /api/translator/console-logs/stream
GET    /api/translator/console-logs/level
PUT    /api/translator/console-logs/level
```

### CLI tools and version

```text
GET  /api/cli-tools/all-statuses
GET  /api/cli-tools/{tool}-settings

GET  /version
GET  /api/version
GET  /api/version/status
GET  /api/version/check
POST /api/version/update           admin
POST /api/version/auto-update      admin
```

### Headroom

```text
POST   /headroom/start | stop | restart
GET    /headroom/status
GET    /headroom/extras
POST   /headroom/extras
DELETE /headroom/extras
GET    /headroom/proxy
```

The same set is also mounted under `/api/headroom/…`.

### MCP

```text
POST /mcp
```

`/mcp` is a Model Context Protocol server — JSON-RPC 2.0 over HTTP — that any
MCP-capable host can drive: Cursor, Claude Desktop, or an agent's own MCP client.
It needs no external process and no headroom proxy running, because the
compression engine it exposes is in-process; the endpoint answers while the
Headroom proxy above is stopped. A GET is `405` — the endpoint is POST-only.

Two things are exposed. First the compression engine's own tools:

| Tool | Does |
|---|---|
| `headroom_compress` | Folds repetitive tool output in a message list and returns the compressed messages plus token accounting. Fail-open: a list with nothing to compress answers `compressed: false` and comes back untouched |
| `headroom_stats` | The process-lifetime counters — compressions and tokens saved |

Then read-only introspection of the gateway, so an MCP client can answer "what is
this install doing" without a dashboard session:

| Tool | Does |
|---|---|
| `gateway_list_combos` | Every combo's name, strategy and member models. An empty list means no combo is configured |
| `gateway_list_providers` | Connected providers as `{provider, active: true}` |
| `gateway_usage_summary` | Requests, errors, prompt/completion tokens, cost and last-used per provider. Optional `since` takes an ISO-8601 date or datetime and defaults to 24 hours ago; it is normalized to UTC first, because usage timestamps are stored as UTC text and a local-offset cutoff would compare lexicographically and drop every row |
| `gateway_health` | Status, uptime, connected-provider and combo counts, compression counters |

The four `gateway_*` tools are read-only by design — an MCP client cannot mutate
gateway state. `headroom://stats` is published as a resource mirroring
`headroom_stats`. The server answers `initialize`, `tools/list`, `tools/call` and
`resources/read`, reports protocol version `2024-11-05`, and returns a JSON-RPC
error for anything else: an unknown method is `-32601 method not found` rather
than a failed request. stdio and SSE transports are out of scope, so a host needs
its HTTP (or "streamable HTTP") transport.

Authentication is the gateway's own client API key, in the two header forms the
proxy routes use — `Authorization: Bearer sk-…` or `X-API-Key: sk-…`. The `?key=`
query form is accepted for `/stream` paths only, so a key in the URL here answers
`401`. Inspecting the surface is one request:

```bash
curl http://localhost:20130/mcp \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer sk-your-api-key' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

Point a host at that URL. Most clients configure servers in an `mcpServers` block:

```json
{
  "mcpServers": {
    "9router-go": {
      "url": "http://localhost:20130/mcp",
      "headers": { "Authorization": "Bearer sk-your-api-key" }
    }
  }
}
```

This is the inbound direction. Outbound, a turn on a CLI-backed ACP lane —
Antigravity (`agy-acp`) or OpenCode (`opencode-acp`) — opens its own MCP
server on an ephemeral loopback port so the CLI can discover the client's tools
for that turn; it is internal to the session and closed when the turn ends.

## Finding an endpoint

Use the search box at the top left to jump straight to an endpoint. Shareable
links you can build:

- `?q=/v1/chat/completions` — every page mentioning that endpoint
- `?q=RTK_ENABLED` — the environment page and any page using that variable
- `api.html#batching` — a specific section inside this page

## Model response timeout in combos

For sequential combo routing, set **Model response timeout** in seconds (decimals
such as `5.3` are fine) in the combo's Edit dialog, or from the compact field on
the combo card. Empty or `0` disables it. The timer covers each model candidate
except the last, including connection selection and waiting for a usable
response. If it expires before output is committed, the router cancels that
candidate and tries the next. The last candidate keeps the gateway's normal
deadline, so the setting never makes a combo fail sooner than it would without
it. An active stream is not cut off by this setting. For non-streaming requests,
the timer covers the wait for the complete response.

Fusion panel timing is separate. A model that times out is left out of that combo
for a grace period (default 5 minutes, set per combo under the timeout in the Edit
dialog; `0` re-includes it on the next request) and then rejoins the chain. If
every model in the chain is inside its grace period, the full chain is used. The
pause is held in memory and resets on restart. Stored as `firstTokenGraceMs` next
to the timeout. The dashboard shows seconds; the setting is stored in milliseconds
as `comboStrategies[comboName].firstTokenTimeoutMs`.
