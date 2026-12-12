### feat(codex): live model discovery from the Codex backend

Codex connections now resolve their model list from the account's own
`GET https://chatgpt.com/backend-api/codex/models?client_version=<cli>` feed
(`internal/handlers/chat/live_catalog_codex.go`), so a model the backend adds
after a gateway build appears in `/v1/models` and the dashboard picker without
waiting for a release that ships a static registry entry (#2255).

| Fact | Source |
|---|---|
| Model ids | `slug` of each feed entry |
| Context window | `context_window`, marked authoritative |
| Extended context | `<id>[1m]` with `max_context_window` when it exceeds `context_window` |
| Review lane | `<id>-review` synthesized per chat model, like upstream's catalog |
| Reasoning levels | `supported_reasoning_levels[].effort`, default `default_reasoning_level` |
| Vision | `input_modalities` contains `image` |

The resolver follows the same rules as every other live catalog: it is skipped
when the operator pinned `enabledModels`, it replaces the static registry for
that connection, and any failure (non-200, timeout, bad JSON) falls back to the
static registry. Entries the backend marks `visibility: hide` (gpt-reserve,
codex-auto-review) stay in the catalog because they are routable and the
registry has always served them. The cold path's existing one-shot OAuth
refresh-and-retry covers an expired access token.

This is a deliberate divergence from upstream `decolua/9router`, whose
`LIVE_MODEL_RESOLVERS` in `src/app/api/v1/models/route.js` has no codex entry
(it discovers Codex models only in the dashboard provider-models route).

Verification:
```
go vet ./internal/handlers/chat/
go test -count=1 -run 'CodexLive|ParseCodex' ./internal/handlers/chat/   # ok
go test -count=1 ./internal/handlers/chat/                               # ok (155s)
```
