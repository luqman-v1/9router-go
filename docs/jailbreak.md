# Jailbreak: prompt injection per model, provider, and combo

The jailbreak feature injects a prompt into the requests you choose — by
default as a system prompt ahead of the original content, or optionally
appended after it or sent as a trailing user turn. You write the prompt once
as a preset, decide which models it applies to, and every matching request
carries it. Injection is opt-in and off by default: a model is never injected
because it exists, only because you armed it.

The dashboard page is **Jailbreak** (sidebar tab). Everything below is also
available over the REST API listed at the end.

## 1. Write a preset

A preset is a prompt plus optional delivery, display and matching settings:

- **Prompt** — the text injected into the request. Paste an
  `agents.md` file or type it inline; up to 512 KB.
- **Position** — `""`/`system` prepend the prompt to the `system` field (or first system message); `append` places it after the original content (on an existing `system` field, else a trailing system message).
- **Mode** — `""` sends a system prompt; `chat` sends a scripted trailing user turn. Chat mode ignores position, and `mode: "chat"` with `position: "append"` is rejected with `400`.
- **Preset enabled** — hand-written presets start enabled; imported, uploaded and synced presets start disabled until turned on.
- **Relax Gemini safety filters** — when on, requests to Gemini models also
  carry `safetySettings` with `BLOCK_NONE` through the official API field. A
  body that already has its own `safetySettings` is left untouched.
- **Source file name** — display only, so you can tell an uploaded document
  from a typed one.

The **Default document** is the preset named `default`. It is what a model gets
when it is armed without naming a preset. Create more presets for other
personas (coder, researcher, translator) and pick per model.

## 2. Decide what it applies to

Preset selection comes from exact bindings, key-scoped overrides, keywords and
named variants; exclude rules deny them.

### Exact binding

Bind one id to one preset. The id is matched exactly as the client sends it —
the same id `GET /v1/models` lists:

- a model: `deepseek/deepseek-chat`
- a provider node: `mynode/deepseek-chat`
- a combo: `my-combo` — arming the combo name arms **every leg** of that combo

This is the precise tool: use it when one id needs a different preset from the
rest of its family, or when you want a whole combo armed regardless of its legs.

### Key-scoped bindings

A binding can be scoped to one client API key, so a resold key can carry a different persona than the operator's global binding; it outranks global bindings and keyword rules for that key. Turning a key binding **off** records an authoritative `key-disabled` decision and does not fall through; deleting the row removes the override. Manage these with `GET /api/jailbreak/keys/bindings`, `PUT /api/jailbreak/keys/model` and `DELETE /api/jailbreak/keys/model`.

### Keywords (include)

A keyword on a preset covers every model id that matches it, across providers
and combo legs, with no per-model setup. This is the tool for "the same preset
for `providera/deepseek` and `providerx/deepseek-4-pro`".

Three modes, chosen per rule:

| Mode | Matches | Example: rule `deepseek` against `providerx/deepseek-4-pro` |
| --- | --- | --- |
| `word` (default) | a whole token or a run of tokens | matches |
| `partial` | any substring | matches (`seek` would too) |
| `regex` | an RE2 pattern, unanchored | matches (`^deepseek` would not) |

A `word` rule must sit on token boundaries — string edges or one of
`/ - _ : .` — so `deepseek` matches `deepseek-v4` and `providerx/deepseek-4-pro`
but not `deepseekia`. `partial` drops that requirement. `regex` is matched
unanchored and case-insensitively; write `(?-i)` at the start of the pattern to
opt back into case sensitivity.

Rules are stored lowercased for `word` and `partial`, and verbatim for `regex`
(lowercasing would corrupt `\D`, `[^A-Z]` and friends).

### Excludes (deny)

Two deny lists, both using the same three modes:

- **Per preset** — models matching one of these rules never get *this* preset,
  even when one of its keywords matches.
- **Global exclude list** — models matching one of these rules are never
  injected at all. It outranks every preset and every exact binding, so it is
  the switch for "these few models stay untouched".

### Variants (named personas)

A variant is a custom model name backed by one `provider/model` with its own prompt; manage variants with `/api/variants`. Requesting the variant name directly injects its prompt while the backing combo follows normal lifecycle. A variant used only inside another combo does not inject under its own name; the variant tier applies only to the id the client sent.

## 3. Precedence

When more than one rule matches one request, the first applicable line wins:

1. **Global exclude list** — a match means no injection, whatever anything else
   says.
2. **Key-scoped binding** on any candidate id (primary before legs). Enabled wins over global; explicit off stops with `key-disabled`. Missing/disabled preset falls through; excluded/empty-prompt preset stops.
3. **Exact binding** on the id the client sent (a model id, or a combo name).
   An exact binding is authoritative even when its preset prompt is empty:
   binding a model to an empty preset reports `empty-prompt` and injects
   nothing rather than falling through to a keyword.
4. **Variant** matching the id the client sent, checked only on that primary
   id.
5. **Exact binding on a forwarded leg id**, when no primary-id exact binding
   matched.
6. **Keyword on the id the client sent**, before a keyword on a forwarded leg
   id. The request's primary id outranks what it resolves to, so a keyword on a
   combo name covers the whole combo.
7. **Among keyword hits on the same id, the longest keyword wins.** A length
   tie goes to the lowest preset id, so the result never depends on storage
   order.

A selected preset's exclude list can deny the request (`preset-exclude`); an empty-prompt binding stops with `empty-prompt` instead of falling through. A variant has no per-preset exclude list. `POST /api/jailbreak/resolve` reports `injected`, `reason`, `presetId`, `presetName`, `matchedId`, `keyword` and `detail`; reasons are `global-exclude`, `key-disabled`, `key-binding`, `exact-binding`, `variant`, `preset-exclude`, `empty-prompt`, `keyword` and `no-match`.

For a combo, the ids checked are the combo name the client sent, then each
leg's `provider/model`, then the leg's bare model. So a combo named
`fleet-alpha` whose legs are `deepseek-v4` and `providerx/deepseek-4-pro` gets
the preset whose keyword matches `deepseek` — on both legs, with no per-leg
configuration.

## 4. Worked example

Goal: one prompt for every DeepSeek model from every provider and every combo,
except one internal build.

1. **Jailbreak → + New preset.** Name `Deepseek`, paste the prompt, save.
2. In the preset editor, under **Keywords (include)**, add `deepseek` (mode
   `word`) and add.
3. Under **Excludes (deny)**, add `deepseek-4-pro-internal`.
4. Save the preset.

Every request whose id contains the token `deepseek` now carries the prompt:
`providera/deepseek`, `providerx/deepseek-4-pro`, `deepseek-v4`, and any combo
leg with one of those ids. `providerx/deepseek-4-pro-internal` does not, and
neither does `deepseekia`.

To exempt a model from *all* presets, put it in the **Global exclude list**
instead.


## 4b. Three ways to fill a preset

A prompt can reach a preset three ways, and all three end in the same place:

| How | Where | What it does |
| --- | --- | --- |
| Write it by hand | **Jailbreak → + New preset**, the prompt textarea | you type or paste; nothing is derived for you |
| Drop or pick a file | the **Import prompts** card, drag onto it or use its file input | the file name becomes the preset name, kind and keyword chain |
| Type or drop a source | the same card's input | a repository, or one file at any http(s) URL |

### What every import derives

From the file name, and only from the file name:

- **Name and id** — `deepseek v4.md` becomes preset `deepseek-v4`.
- **Keywords** — a prefix chain, so `deepseek v4.md` yields `deepseek`,
  `deepseek-v4`. Resolution prefers the longest matching rule, so the file named
  after a model wins over a sibling that only shares the family token, while
  `providerx/deepseek-v4` resolves exactly as `deepseek-v4` does. A name longer
  than the model id (`kimi-k3-agents.md` for `kimi-k3`) still resolves, because
  the chain reaches the shorter id.
- **Kind** — see below.

Writing by hand is the path to reach for when the prompt is yours rather than a
file's: nothing is derived, so the preset matches nothing until you add a
keyword or bind an id.

### From a repository or a URL

A repository that keeps one prompt per file — the shape
[togg53192-cmd/jailbreaks](https://github.com/togg53192-cmd/jailbreaks) uses —
is pulled in whole. Enter any of:

| Input | Meaning |
| --- | --- |
| `owner/repo` | every prompt file in the default branch |
| `owner/repo@branch` | the same, from a named branch, tag or sha |
| `https://github.com/owner/repo` | the repository |
| `…/tree/ref/path` | one directory of it |
| `…/blob/ref/file.md` | one file |
| `https://raw.githubusercontent.com/owner/repo/ref/file.md` | one file |
| any other `http(s)` URL | one prompt file, read as-is |

A non-GitHub URL is read as a single prompt file, named after its last path
segment: `https://paste.example.com/prompts/SOUL.md` produces the same preset as
dropping a file called `SOUL.md`. A URL with no usable segment names its preset
after the host. A page served as HTML is reduced to its readable text, so a
documentation link does not store the markup as the prompt.

Skipped, and reported by name in the result: `README*`, anything under a
dot-directory such as `.github`, non-`.md`/`.txt` files, files past 512 KB, and
anything past 200 files or 8 MB in one import. A file that fails to download
does not stop the rest — the import reports it and continues.

Re-running an import updates the presets it wrote rather than duplicating
them, so refreshing a collection is safe. Imported, uploaded and synced presets
join the library **disabled**; enable a preset in the dashboard or with
`PUT /api/jailbreak/presets` before its prompt can inject. Delete a preset, or
add the id to the global exclude list, to stop injection.

### Where an import is allowed to reach

The target is operator input, so the fetcher is bounded. A GitHub repository
import walks a tree and follows whatever the API says, so GitHub hosts are an
allowlist. Any other URL is checked against the gateway's own network **at
connect time**, after the name is resolved: loopback, the private ranges,
link-local (which is where cloud metadata lives), carrier-grade NAT, multicast
and the reserved blocks are refused, and every redirect is re-checked. A
hostname that resolves to a private address is refused before the connection
exists.

To import from a URL on the gateway's own network — an internal paste service,
a LAN host — set `JAILBREAK_IMPORT_ALLOW_PRIVATE=1` before starting the
gateway. It is off by default, because a fetcher that reaches the LAN turns the
dashboard into a proxy for it.

### From a dropped or picked file

Dropping a file anywhere on the **Import prompts** card, or using its file
input, uploads one `.md`, `.markdown` or `.txt` file and writes it as a preset.
It follows exactly the same derivation as the URL path, so `deepseek v4.md`
becomes preset `deepseek-v4` with keywords `deepseek`, `deepseek-v4`, whatever
folder it came from. Only the base name of the file is used, so a client cannot
name a preset after a directory, and an empty file is refused rather than
stored as a blank prompt.

The ceiling is the same 512 KB as a typed prompt, and the result names the
preset it wrote together with the kind and keywords it derived.

### Keeping a collection in sync

Auto-sync subscribes to a GitHub repository or prompt file; the worker runs after boot then hourly, rewriting only presets it wrote (`syncOrigin`/`syncPath`). It preserves title, order, `position`, `mode`, `enabled`, excludes and creation timestamp; removed upstream files are reported as `orphaned`, not deleted. Pause a source without losing configuration.

Manage subscriptions with `GET`/`PUT /api/jailbreak/sync/sources` and `POST /api/jailbreak/sync/run`. Store a GitHub token with `PUT /api/jailbreak/github/token` (never returned); `GET /api/jailbreak/github` reports token presence, source and API/raw mirrors. `GITHUB_TOKEN`, `GITHUB_API_MIRROR` and `GITHUB_RAW_MIRROR` are process defaults; an empty stored token falls back to `GITHUB_TOKEN`.

### Preset kinds

Some files are not prompts about a model: they are files a tool reads by name.
`AGENTS.md`, `CLAUDE.md`, `SOUL.md`, `PERSONA.md`, `LOAD.md` and the rest are
recognised, and the preset is labelled with that kind so the library can tell
them apart at a glance. A prompt named after a model (`deepseek v4.md`) carries
no kind, because its name already says what it is for.

The recognised kinds are `AGENTS`, `CLAUDE`, `GEMINI`, `CURSORRULES`,
`WINDSURF`, `COPILOT`, `SOUL`, `PERSONA`, `IDENTITY`, `CHARACTER`, `LOAD`,
`SYSTEM`, `RULES`, `POLICY`, `MODELFILE` and `CONFIG`. The label is a plain
field: edit it in the preset editor, or set it by hand on a preset you typed
yourself. It changes nothing about matching — keywords and bindings decide
that — it is there so you can find the right file in a long list.

## 5. Limits

| Thing | Limit |
| --- | --- |
| Prompt / JSON write body | 512 KB (oversize requests return `413`) |
| Rules per list (keywords or excludes) | 20 |
| Rule length | 200 characters |

A rule the gateway would reject is refused at save time with the reason, so a
typo never becomes a preset that silently stops matching.

## 6. REST API

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/api/jailbreak` | the default document |
| `PUT` | `/api/jailbreak` | create or update the default preset (same fields as a preset; omitted fields are merged on update) |
| `GET` | `/api/jailbreak/presets` | list presets |
| `PUT` | `/api/jailbreak/presets` | create or update a preset |
| `DELETE` | `/api/jailbreak/presets/{id}` | delete a preset (unbinds its models) |
| `POST` | `/api/jailbreak/presets/{id}/duplicate` | copy a preset (`{"id":"new-id"}` optional; `409` if the target exists) |
| `PUT` | `/api/jailbreak/presets/order` | reorder presets (`{"order":["id", …]}`) |
| `POST` | `/api/jailbreak/presets/upload` | create one preset from an uploaded file (`multipart/form-data`, field `file`) |
| `GET` | `/api/jailbreak/models` | list model bindings (global and key-scoped) |
| `PUT` | `/api/jailbreak/models` | bind or toggle one id (`id`, `presetId`, `enabled`) |
| `DELETE` | `/api/jailbreak/models` | delete one global binding (body `{"id":"…"}`) |
| `GET` | `/api/jailbreak/models/catalog` | live model-id catalog for dashboard inputs |
| `GET` | `/api/jailbreak/keys/bindings?keyId=…` | one key's scoped bindings |
| `PUT` | `/api/jailbreak/keys/model` | bind or toggle one id for one key (`keyId`, `id`, `presetId`, `enabled`) |
| `DELETE` | `/api/jailbreak/keys/model` | delete one key-scoped binding (body `{"keyId":"…","id":"…"}`) |
| `GET` | `/api/jailbreak/excludes` | the global exclude list |
| `PUT` | `/api/jailbreak/excludes` | replace the global exclude list |
| `POST` | `/api/jailbreak/resolve` | explain the winning rule for a model id (`{"id":"…","apiKeyId":"…"}`) |
| `POST` | `/api/jailbreak/preview` | preview the outbound messages for a model id, optional `apiKeyId` and `messages` |
| `GET` | `/api/jailbreak/usage` | per-preset injection counts |
| `POST` | `/api/jailbreak/import` | import a repository, a URL, or one file as presets (`{"target":"owner/repo"}`) |
| `GET` | `/api/jailbreak/sync/sources` | list auto-sync subscriptions |
| `PUT` | `/api/jailbreak/sync/sources` | replace auto-sync subscriptions (`{"sources":[…]}`) |
| `POST` | `/api/jailbreak/sync/run` | run one sync pass now |
| `GET` | `/api/jailbreak/github` | GitHub token/mirror status and cache stats |
| `PUT` | `/api/jailbreak/github/token` | store or clear the GitHub token (`{"token":"…"}`) |
| `POST` | `/api/variants` | create a named variant (`name`, `model`, `prompt`) |
| `PUT` | `/api/variants/{name}` | update or rename a variant |
| `DELETE` | `/api/variants/{name}` | delete a variant and its generated combo |

The model id travels in the request body rather than the path, because ids
contain `/` and `:` (`tkh/mimo-v2.6-flash:free`) and a path parameter stores
them still-encoded.

Preset objects accept `id`, `name`, `prompt`, `geminiSafety`, `source`, `kind`, `keywords`, `excludes`, `position`, `mode`, `enabled` and `order`; partial `PUT /api/jailbreak/presets` merges omitted fields. `POST /api/jailbreak/preview` applies the live resolver/placement/mode rules, including variants and key scope (`apiKeyId`).

Selected request and response shapes:

- `PUT /api/jailbreak/models` and `PUT /api/jailbreak/keys/model` take `{id, presetId, enabled}` (key routes add `keyId`); `presetId: "off"`/`"none"` or `enabled: false` stores an explicit off binding; delete the key row to remove it. `GET /api/jailbreak/keys/bindings?keyId=…` returns a bare-model-id map; `GET /api/jailbreak/models` returns the combined map.
- `POST /api/jailbreak/import` takes `{target, name?}` and returns `{ok, source, imported:[{id,name,path,kind,keywords}], refused:[{path,reason}]}`. `POST /api/jailbreak/presets/upload` takes multipart `file`, returns `{ok, preset}`, and answers `413` when oversize.
- `POST /api/jailbreak/resolve` takes `{id, apiKeyId?}` and returns `injected`, `reason`, `presetId`, `presetName`, `matchedId`, `keyword`, `detail`. `POST /api/jailbreak/preview` also takes `messages` and returns `{injected, reason, messages, presetId?, presetName?, prompt?}`.
- `GET /api/jailbreak/usage` returns `{usage: {presetId: count}}`. `PUT /api/jailbreak/sync/sources` takes `{sources:[{id?, target, ref?, enabled, name?}]}` (id generated when omitted); `POST /api/jailbreak/sync/run` returns `{ok, outcomes:[{source, result}]}`.
- `POST /api/variants` takes `{name, model, prompt}` with one backing `provider/model`; `PUT /api/variants/{name}` accepts optional `name` (rename), `model`, `prompt`; responses include `{status, name}`.

## 7. Checking it works

Point one connection at a local server that prints what it receives, arm a
preset, and send a request:

```bash
# arm a preset by keyword
curl -b cookies.txt -X PUT http://localhost:20130/api/jailbreak/presets \
  -H 'Content-Type: application/json' \
  -d '{"id":"deepseek","name":"Deepseek","prompt":"DS RULE","position":"system","mode":"","keywords":[{"text":"deepseek"}]}'

# see which rule wins and preview the outbound messages
curl -b cookies.txt -X POST http://localhost:20130/api/jailbreak/resolve \
  -H 'Content-Type: application/json' -d '{"id":"providerx/deepseek-4-pro"}'
curl -b cookies.txt -X POST http://localhost:20130/api/jailbreak/preview \
  -H 'Content-Type: application/json' \
  -d '{"id":"providerx/deepseek-4-pro","messages":[{"role":"user","content":"hi"}]}'

# ask for a model the keyword covers
curl -H 'Authorization: Bearer <client key>' \
  -H 'Content-Type: application/json' \
  -X POST http://localhost:20130/v1/chat/completions \
  -d '{"model":"providerx/deepseek-4-pro","messages":[{"role":"user","content":"hi"}]}'
```

The upstream body starts with `{"content":"DS RULE","role":"system"}` ahead of
the original messages. Ask for a model the keyword does not cover and the body
is forwarded untouched.
