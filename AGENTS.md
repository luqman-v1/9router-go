# 9router-go — Team Engineering & AI Collaboration Guidelines

This repository (`9router-go`) is the high-performance, native Golang implementation and companion of [**decolua/9router**](https://github.com/decolua/9router).

---

## 1. Upstream Source of Truth & Local Reference

Whenever you implement features, fix bugs, add providers, update routing logic, or verify API parity, **always treat the upstream project as the behavioral specification**.

- **Upstream Repository**: `https://github.com/decolua/9router`
- **Local Clone Path**: `/Users/luqmannul.hakim/htdocs/9router`

### Parity Protocol
1. **Merged-Only Upstream Mandate (Strictly No Speculative Ports)**:
   - **Port ONLY what is already merged** into upstream's default branch (`main`/`master`) or published in an upstream release tag.
   - **STRICTLY FORBIDDEN**: Never port from open pull requests, draft PRs, speculative feature proposals, or unverified discussion issues (e.g. open feature threads or experimental detection-evasion ideas).
   - **Why**: Unmerged upstream PRs and open proposals are unproven in production, frequently rejected upstream, or carry speculative headers/payloads that trigger provider WAF bans (such as GCP 403 on Antigravity or ad-gate lockouts on Free-Pi).
   - If an issue or contributor requests a feature citing an open upstream PR/issue, refuse or defer it until upstream formally merges, tests, and verifies the change in production.
2. **Always Inspect Local Upstream First**:
   - Before writing or modifying logic, inspect the corresponding code in `/Users/luqmannul.hakim/htdocs/9router`.
   - Check upstream git history, PRs, issues, and vitest unit tests in `/Users/luqmannul.hakim/htdocs/9router/tests/` to understand edge cases, headers, and protocol nuances. Confirm that the reference commit is genuinely part of upstream `main` history (`git -C /Users/luqmannul.hakim/htdocs/9router branch --contains <commit>`).
3. **Behavioral Compatibility (100% Contract Match)**:
   - Request and response schemas for `/v1/*` (Chat Completions, Messages, Embeddings, Audio, Models).
   - Dashboard endpoints `/api/*` (Connections, Combos, ProxyPools, Settings, ProviderNodes, Usage, Auth).
   - Combo expansion, model fallback, account rotation, and strike-breaker quota handling.
   - SQLite database compatibility (`~/.9router/db/data.sqlite`).
4. **Changelog Tracking**:
   - When porting features or fixes, reference the upstream merged commit/PR in
     your `.changes/<pr-number>-<slug>.md` fragment (e.g. `upstream
     decolua/9router#4197 parity`). **Never write it into `CHANGELOG.md`** — see
     §7.6 for the rule and the reason behind it.

### Secondary Reference: OmniRoute (source of many feature requests)

Some feature issues in this repo are not parity requests against `decolua/9router` — they are **port requests sourced from OmniRoute**, cited by a file path inside that repo (e.g. issue #38 cites `src/lib/usage/codexResetCredits.ts`).

- **Reference Repository**: `https://github.com/diegosouzapw/OmniRoute` — TypeScript/Next.js, MIT, a *sibling* gateway project (not this repo's upstream). It vendors its own `open-sse/` tree under the `@omniroute/open-sse` package alias, so its provider/executor layout is recognizable but **not** the same as `decolua/9router`'s.
- **When an issue cites OmniRoute**, treat the cited file as the *feature specification*. Do not guess its contents and do not port from memory.

**OmniRoute Porting Protocol**
1. **Fetch the cited file first**, from raw: `https://raw.githubusercontent.com/diegosouzapw/OmniRoute/main/<path>`. Fetch the related UI component too (dashboard modals live under its `src/app/` tree) — the port must match the dashboard *behavior*, not just the API shape.
2. **Port the contract, not the code**: endpoints, request/response payloads, error status codes, and filter/sort rules. Never transliterate TypeScript into Go (see §4.A).
3. **Map by responsibility** — OmniRoute `src/lib/usage/*.ts` → `internal/handlers/dashboard/` + `web/src/api/client.ts`; `open-sse/executors/` → `internal/proxy/executor/`; `src/app/` components → `web/src/`.
4. **OmniRoute is secondary**. Where it conflicts with `decolua/9router`, the §1 parity rules win; record the deliberate divergence in your `.changes/` fragment (§7.6), never in `CHANGELOG.md`.
5. **Provider IDs are not portable verbatim.** OmniRoute has its own catalog. Map to `9router-go` provider IDs and obey §3 (strict provider isolation — no cross-provider aliasing or model hijacking).
6. **Preserve upstream error semantics.** OmniRoute surfaces typed error classes with explicit status codes (e.g. `409 no_credit`); port that distinction rather than collapsing every upstream failure into one generic error.

### Secondary Reference: 9router-pro (source of operator-facing features)

Some feature issues here are sourced from **9Router Pro**, a community edition of
the same upstream gateway. Cite it by file path or by its release tag.

- **Reference Repository**: `https://github.com/giienew/9router-pro` — a fork of
  `decolua/9router` published as `v<upstream>-pro.<n>` tags. It is a *sibling*
  edition, not this repo's upstream: its dashboard is still React/Next.js, and
  its `open-sse/` tree is the vendored upstream one.
- **Scope of the authorisation, deliberately narrow.** Pro is a legitimate
  reference for **operator-facing behaviour** — a policy, a guard rail, a
  per-entity control an operator can see and change. It is **not** a reference
  for wire-protocol parity (§1 still governs `/v1/*` and `/api/*` contracts), and
  it is not authority to port its UI. Only the behaviour is ported; the
  dashboard here stays the Svelte 5 one this project already has.
- **Numbers are not self-justifying.** A Pro default (a cooldown, a threshold, a
  cycle count) must be stated in the `.changes/` fragment as coming from Pro,
  with the tag it came from, and the fragment must not imply upstream parity for
  it. If a merged `decolua/9router` commit carries the same behaviour, cite that
  instead — Pro is the fallback when upstream has none.

**9router-pro Porting Protocol**
1. **Read the cited source, never from memory.** Clone or fetch the tag named in
   the issue (`git clone --depth 50 https://github.com/giienew/9router-pro`) and
   read the actual file; a Pro changelog line is a summary, not a spec.
2. **Port the behaviour, not the UI.** A Pro dashboard card becomes the
   equivalent surface in `web/src/components/`, built from the design tokens in
   §6.C — never a transliteration of its React component.
3. **Keep provider isolation (§3).** Pro's catalog and its provider ids are its
   own; map to this repo's ids and never cross-alias a model between providers.
4. **A Pro-only feature is not upstream parity.** Say so in the fragment, and do
   not list it on the parity page as an upstream match.
5. **License check before porting.** Pro is MIT over `decolua/9router`'s MIT; keep
   the upstream attribution that `README.md`'s Credits section carries.

### Secondary Reference: magpie / magpie-community plugins (Qoder wire contract)

For **Qoder (`qoder`, `qoder-cn`) work only**, `yetone/magpie` and its community
plugin are a merged-only behavioral reference alongside `decolua/9router`:

- **Core repository**: `https://github.com/yetone/magpie` (default branch `main`).
  Its built-in Qoder sign-in/requests are retired; what remains is the account
  migration (`internal/provider/migrate_qoder.go`) and the daily check-in caller
  (`internal/provider/qoder_checkin.go`).
- **Authoritative Qoder wire contract**:
  `https://github.com/magpie-community/plugins/tree/main/packages/qoder` —
  the `@magpie-community/opencode-qoder-auth` package (v0.2.71 at the reference
  commit). `packages/qoder/index.mjs` is the request/SSE/queue/check-in
  implementation; `packages/qoder/README.md` documents every URL, header, error
  code, model-list rule and retry path. `packages/qoder/*.test.mjs` are the
  upstream edge-case tests.
- **Reference commits pinned by this repo**: magpie
  `acc358f071bf64730eadc1704956f8686a9d7359`, plugins
  `afe4c086436099db7fb53b7e80ab54d04b654015` (both on `main`, 2026-11-17).
  Verify newer merges with `git log`/`git branch --contains` before porting.

**magpie Qoder porting protocol**
1. **Merged-only, same as §1.** Use only commits on the plugin's `main` branch
   or a published npm release. Never port from an open PR or a discussion.
2. **The plugin README + tests are the spec.** Read `packages/qoder/README.md`
   and the relevant `*.test.mjs` first; do not guess Qoder's envelope, queue or
   error codes from memory.
3. **Port the contract, not the JavaScript.** Implement in idiomatic Go using
   the streaming, pooling and typed-struct rules in §4. Do not transliterate
   `index.mjs` into Go.
4. **Strict provider isolation still applies.** Qoder and Qoder CN keep their
   own hosts, credentials, models and account state; neither is ever aliased to
   the other or to any sibling provider (§3). The ported check-in keeps both
   sites separate (`internal/qodercheckin`).
5. **§1 wins on conflict.** Where the plugin disagrees with `decolua/9router`,
   keep the decolua behavior for the shared gateway contract and record the
   deliberate divergence in the `.changes/` fragment (§7.6).
6. **No new dependency.** The Qoder port uses only the standard library and
   packages already in `go.mod` (§4.F).

---

## 2. Architecture & Codebase Mapping

| Upstream Path (`/Users/luqmannul.hakim/htdocs/9router`) | 9router-go Path | Description & Role |
| :--- | :--- | :--- |
| `open-sse/translator/` | `internal/translator/` | Protocol format converters (OpenAI ↔ Claude Messages ↔ Gemini ↔ Antigravity). |
| `open-sse/executors/` | `internal/proxy/executor/`, `internal/proxy/` | Upstream provider callers, SSE stream adapters, tool ID repair, cloaking. |
| `open-sse/providers/registry/`, `open-sse/config/providerModels.js` | `internal/providers/` | Provider definitions (120+), model catalogs (`registry_models.go`), aliases (`aliases.go`), OAuth (`oauth.go`). |
| `open-sse/handlers/chatCore.js`, `src/sse/handlers/chat.js` | `internal/handlers/chat/` | Chat routing, combo fallback, fusion, resolution, quota handling. |
| `open-sse/rtk/` | `internal/tokensaver/` | Prompt token compression (RTK), Caveman, and Ponytail system prompts. |
| `src/app/api/` (Next.js API routes) | `internal/handlers/dashboard/`, `internal/handlers/` | Dashboard REST & SSE APIs (connections, combos, proxypools, usage, settings). |
| `src/lib/db/` | `internal/db/` | SQLite database layer (using pure-Go `modernc.org/sqlite`). |
| `src/app/` (Next.js React 19 Frontend) | `web/src/` | Dashboard UI: Built with **Svelte 5 + Vite 8**, embedded into the binary via `web/embed.go`. |
| `cli/` (npm launcher package) | `cmd/9router-go/main.go` | Single-binary CLI launcher and runtime daemon. |
| `tests/` (Vitest suites) | `*_test.go` | Go unit and integration test suites. |

---

## 3. Provider Independence & Anti-Hardcoding Principles (STRICTLY MANDATORY)

Every upstream provider in this repository (`antigravity`, `opencode`, `claude`, `codex`, `cline`, `freebuff`, `xai`, `gemini-cli`, `qoder`, etc.) is **strictly distinct, independent, and isolated**. You **MUST NEVER** merge, conflate, cross-alias, or hijack one provider into another.

### A. Strict Provider Isolation (No Cross-Hijacking)
1. **Never Confuse or Conflate Providers**:
   - `antigravity` is **NOT** `opencode`. They have completely separate upstream APIs, different authentication mechanisms (Google Cloud Code OAuth tokens vs OpenCode public tokens), and separate model catalogs.
   - A request targeted at `ag/<model>` or `antigravity/<model>` must **always and only** be routed to the Antigravity executor.
   - An OpenCode model (e.g. `space-bunny-free`, `muse-spark-*`, `big-pickle`, `*-free`) belongs exclusively to `opencode` (`oc/`). It must **never** be injected into, aliased to, or redirected from Antigravity.
2. **Zero Cross-Provider Aliasing**:
   - `ResolveProviderProxyPoolID` and connection lookups must only check genuine aliases (e.g. `ag` ↔ `antigravity`, `oc` ↔ `opencode`, `cline` ↔ `clinepass`). Never fall through from `antigravity` to `opencode` or vice versa.

### B. Ban on Hardcoded Model Rewrites
- **No Substring-Based Provider Switching**:
  - ❌ `if (provider == "antigravity" || provider == "ag") && strings.Contains(model, "muse-spark") { provider = "opencode" }` (Strictly forbidden).
  - ❌ `if isOpenCodeModel(model) { provider = "opencode" }` (Strictly forbidden).
- **Uniform Provider Handling**:
  - Every provider must handle all of its models uniformly ("seluruh provider disamakan").
  - Routing decisions must be driven by explicit catalog registration, model aliases in the database, custom provider node prefixes, or standard `provider/model` wire syntax—**never by ad-hoc string inspections**.

### C. General vs Custom Abstractions
- **Shared / General Abstractions**:
  - If a mechanism is general across providers (e.g. streaming SSE adapters, HTTP retry with direct fallback on proxy errors, token estimation, client session resolution), encapsulate it into an agnostic, generally named package or helper:
    - ✅ `proxy.NewFallbackTransport(...)`
    - ✅ `proxy.ForwardOpenAI(...)`
    - ✅ `handlerutil.ExtractSessionID(r)`
    - ✅ `translator.ConcealFingerprintTools(...)`
- **Provider-Specific Custom Logic**:
  - If a provider has unique protocol requirements, custom headers, or quirky payload envelopes, build a dedicated, self-contained executor or handler file:
    - ✅ `internal/translator/antigravity.go` (Google Cloud Code assist envelope)
    - ✅ `internal/proxy/executor/freebuff.go` (Freebuff multi-session & client_id cloaking)
    - ✅ `internal/proxy/executor/opencode.go` (OpenCode fingerprinting & Responses API transformation)
    - ✅ `internal/handlers/media/antigravity_image.go` (Antigravity image generation)
  - **Rule**: Provider-specific custom logic must stay strictly within that provider's execution path. It must **never** leak into generic routing, sibling provider paths, or universal middleware.

### D. Dashboard & UI Parity Discipline
- **Respect Registry Flags (`modelsFetcher`)**:
  - The "Suggested free models" UI section must strictly depend on the provider's `modelsFetcher` declared in the catalog.
  - Never add artificial `else if (providerId === '...')` blocks in `ProviderDetailView.svelte` to inject models from one provider into another.
  - Buttons like `Import from /models` must only appear for providers that genuinely support dynamic catalog discovery upstream (`cline`, `clinepass`, `qoder`, `qoder-cn`).

### E. Provider Add/Update: Capability & Context-Window Parity Gate (STRICTLY MANDATORY)
Whenever you **add a provider, add/update a model, or touch routing limits**, you MUST verify the resolved capability and context window against upstream **before** declaring it done. A model that falls to the substring floor (`128000/4096`, `131072/8192`) while a real window exists upstream is a regression, even when every test passes. This rule exists because that exact class shipped `nous/qwen/qwen4-max` at 131k instead of 1M, and ~120 more entries sat on the floor until a full-catalog sweep found them.

1. **Check the resolved value, not the table entry.** Call `providers.GetCapabilitiesDetailForModel(providerID, model)` (and `GetCapabilitiesForModel`) and confirm `ContextWindow`/`MaxOutput` match the source. The resolution precedence is: custom caps → `providerTokenLimits` → `providerCapabilities` → canonical static → `GetCatalogLimits` (models.dev) → pattern/exact caps → `GetModelTokenLimits` (substring) → floor. A row can exist in one table and still lose to an earlier, window-less entry — verify the *effective* result.
2. **Source of truth for the window is the provider's own feed first.** Where the provider publishes `/v1/models` (or a `modelsFetcher`), that feed's `context_length`/`contextLength`/`limit.context` is authoritative; the live-feed resolver (`internal/handlers/chat/live_catalog_modelsfeed.go`) must read it. Static tables are the accurate *fallback* when the feed is unreachable — not the primary source. Cross-check models.dev per-gateway entries and the upstream merged tables (`open-sse/providers/capabilities.js`, `providerModels.js`) for the static fallback. **Custom nodes included:** an `openai-compatible-*`/`anthropic-compatible-*` connection fetches its *own* configured `baseUrl` feed (`fetchCompatibleNodeModels`, same parser), never the registry provider's catalog — the compatible dispatch case precedes the registry-feed case, and the node's stated limits outrank the static family guess.
3. **Sync limits across every lane the provider serves.** A model reachable through free/paid/zen/go/reseller lanes (e.g. `opencode`/`opencode-zen`/`opencode-go`, `ag`/`antigravity`) must resolve the same window on each lane. Pin only `ContextWindow`/`MaxOutput` per lane; leave `Reasoning`/`ThinkingFormat` on the upstream-synced resolution so the `thinking_levels.json` fixture (1829 pairs) stays green. Do not force a window onto a deliberate divergence (grok probe, fable adaptive, gemini-web, EOL rows).
4. **Full sweep, not spot checks.** For any data-correctness change to limits/capabilities, sweep the whole published catalog (`ProviderModels` × `GetCapabilitiesDetailForModel`), not just the provider you were asked about. Classify every floor hit: non-LLM (window N/A), router/web mode, floor-is-the-true-window, real bug with a source, or genuinely unpublished. Fix the ones with a source; never invent a number for the unpublished ones.
5. **Pin it with a regression test.** Add the model to `internal/providers/catalog_sweep_test.go` (`TestCatalogSweepNoFloorWhereSourceExists`) or a focused table-driven test asserting the exact window. A capability/limit fix without a test that fails on the floor value is not done.
6. **Catalog reader sanity.** If the model id carries a vendor namespace or `:suffix` (`hf:openai/gpt-oss-120b`, `meta-llama/...:free`), confirm `GetCatalogLimits` resolves it via `catalogBaseID` and that the provider has its models.dev alias in `ProviderAliases` (`together→togetherai`, `github→github-copilot`, `kilo-gateway→kilo`, `codex→openai`). A missing alias silently drops the whole provider's catalog to the floor.
7. **Verify both client lanes, not just the wire.** Every provider is reachable from two client lanes — OpenAI (`POST /v1/chat/completions`, `HandleChatCompletions`) and Claude (`POST /v1/messages`, `HandleMessages`) — and they converge only after `TranslateClaudeToOpenAI`. That translation drops whatever `ClaudeRequest`/`OpenAIRequest` (`internal/translator/types.go`) do not model: today `metadata` (Claude Code's `metadata.user_id` session) and `prompt_cache_key` never reach an OpenAI-lane upstream, and Claude content blocks (`tool_result`, `<system-reminder>`) reshape the first user message every turn. So a fix verified on the OpenAI lane alone is **not** verified: before declaring done, confirm the Claude lane too — session/affinity identity (`handlerutil.ExtractSessionID` reads headers only; a body-carried id must be lifted into ctx, as `claudeSessionIDFromBody` now does in both handlers), conversation pinning for `BindsConversations` providers, and any per-request body field the executor rebinds on recovery. Add a regression test whose body is shaped like the failing lane (Claude content blocks + `metadata`), not only the lane your client happened to use. The free-pi ownership 403s on Claude Code deep-research shipped twice (§3.E) because both fixes were proven on the OpenAI lane only.

---

## 4. Golang Engineering & Optimization Principles
> **CORE MANDATE: Do NOT blindly transliterate JavaScript / TypeScript into Go!**  
> While the observable external behavior and API contract must match upstream 100%, the internal Go implementation must leverage Go's performance, strong typing, low memory footprint, and idiomatic concurrency.

### A. Performance & Zero-Allocation Streaming
- **Stream, Don't Buffer**:
  - Upstream JS often buffers entire response bodies or converts buffers to strings. In Go, stream SSE chunks directly using `io.Reader`, `io.Writer`, `bufio.Reader`, or `bufio.Scanner`.
  - Avoid buffering whole LLM streaming responses in memory unless modification/repair is strictly required.
- **Minimize Memory Allocations**:
  - Reuse byte slices and buffers with `bytes.Buffer` or `sync.Pool` in hot proxy forwarding paths.
  - Avoid unnecessary `[]byte(str)` and `string(bytes)` conversions in hot loops.
  - Use `json.RawMessage` to forward opaque/passthrough payload segments without unmarshaling into generic intermediate `map[string]any`.
- **HTTP Transport Hygiene**:
  - Reuse `*http.Client` instances with pooled `http.Transport` (`MaxIdleConnsPerHost`, keep-alives enabled, appropriate response header timeouts). Never instantiate an unconfigured `&http.Client{}` per request.
- **SQLite Access: One Read Per Page, Never N+1 (STRICTLY MANDATORY)**:
  - Never issue a query per row inside a loop over query results. A list endpoint that reads related data per row pays 1 + N statements and one ledger pass per row; on the §4.G hardware that pattern measured ~700 ms for one dashboard list (GET /api/keys on a 108k-row ledger, fixed 2026-10-29).
  - Batch the read: one statement over the whole page with an `IN (...)` list or a `VALUES` CTE. In-repo patterns to copy: `GetAllowedModelsForKeys` (`internal/db/modelaccess.go`), `GetPlansForKeys` (`internal/db/plans.go`), `GetApiKeyTokenUsageForKeys` (`internal/db/quota_reset.go`).
  - The batched statement must be answered from an index, not a scan. Run `EXPLAIN QUERY PLAN` before merging; any `SCAN <table>` on a large table means stop and reshape or add the index. Covering composites beat bare equality indexes when the statement aggregates columns (see the `idx_uh_apikey_tok` / `idx_uh_clientkey_tok` pair and `supersededIndexes` in `internal/db/schema.go`).
  - Pin the plan with a unit test so a later schema edit cannot silently reintroduce the scan (patterns: `TestGetApiKeyTokenUsageForKeysQueryPlan`, `TestUsageHistoryClientKeyIndexExists`).
  - Hoist correlated scalar subqueries out of per-row predicates: SQLite re-evaluates them for every candidate row, which cost 2.5x the whole per-key path on that same ledger. Read such a value once per page and pass it as a CTE column or bound parameter instead.

### B. Concurrency & Goroutine Safety
- **Context Propagation**:
  - Always accept and propagate `context.Context` down to database queries, HTTP requests, and background workers. Respect client disconnections (`r.Context()`) immediately to abort in-flight upstream LLM calls.
- **Prevent Goroutine Leaks**:
  - Every spawned goroutine must have a deterministic lifecycle tied to a context or channel exit condition.
- **Concurrency Control & Synchronization**:
  - Guard mutable shared state (token caches, strike counters, rate limiters, proxy pools) using unexported `sync.RWMutex` / `sync.Mutex` followed immediately by `defer mu.Unlock()`.
  - Never concurrently read/write Go maps without mutex protection.
  - Use `golang.org/x/sync/singleflight` to collapse duplicate concurrent requests for identical external resources (e.g. OAuth token refresh, remote catalog sync).

### C. Type Safety vs Dynamic JSON
- **Strong Typing Over `map[string]any`**:
  - Use strongly typed structs for known wire protocols (OpenAI Chat Completions, Anthropic Messages, Gemini GenerateContent, Antigravity envelopes).
  - Use unexported fields or typed wrappers instead of passing untyped maps across package boundaries.
  - Reserve `any` / `map[string]any` strictly for dynamic, provider-specific, or open-ended passthrough payloads.
- **Enumerations for closed value sets**: Represent finite, known-at-build-time choices with named enum-like types and constants instead of repeating raw string literals in logic, comparisons, switches, or serialized state. In Go, define a named type with constants; in TypeScript, prefer a string-literal union (or an `enum` when runtime enumeration is needed). Reuse the canonical definition across callers.
- **Do not force enums onto open-ended values**: Keep strings for user input, provider/model IDs, URLs, paths, arbitrary JSON keys, protocol values that must remain extensible, and exact wire-format literals where a named constant alone is appropriate. Preserve required JSON/API wire values when introducing typed enums.
- **No duplicated string checks for closed sets**: If a string represents a finite internal mode, status, kind, or category, compare against the named constants/type rather than embedding its literal at each use site. Validate external input against the canonical set at the boundary.
- **Clean JSON Serialization**:
  - Use accurate struct tags (`json:"fieldName,omitempty"`). Omit zero-value fields when required by upstream provider specs.

### D. Code Style, Modularity & Concise Go (`github.com/samber/lo`)
- **Concise & Expressive Functional Patterns (`github.com/samber/lo`)**:
  - Always prefer [`github.com/samber/lo`](https://github.com/samber/lo) to eliminate verbose, handwritten loop boilerplate and multi-line conditional assignments. `samber/lo` is already a direct dependency in `go.mod`.
  - **Slices & Collections**: Use `lo.Map`, `lo.Filter`, `lo.FilterMap`, `lo.FlatMap`, `lo.Contains`, `lo.Find`, `lo.Uniq`, `lo.GroupBy`, and `lo.KeyBy` instead of manual accumulator loops (`var out []T; for ... if ... out = append(out, ...)`).
  - **Ternary & Defaults**: Use `lo.Ternary(cond, a, b)` instead of multi-line `if/else` variable assignments. Use `lo.Coalesce(val, fallback)` instead of cascading `if val != ""` fallback chains.
  - **Pointers & References**: Use `lo.ToPtr(v)` and `lo.FromPtr(p)` (or `lo.FromPtrOr(p, defaultVal)`) instead of declaring temporary variables just to take their address (`tmp := v; &tmp`).
  - **Maps & Sets**: Use `lo.Keys(m)`, `lo.Values(m)`, `lo.PickBy(m, predicate)`, `lo.Invert(m)`, and `lo.Assign(m1, m2)` instead of manual iteration to extract keys or merge maps.
  - **Batching & Partitioning**: Use `lo.Chunk(slice, size)` and `lo.PartitionBy(slice, predicate)` for cleanly chunking or splitting items.
- **Cognitive Complexity**: Maintain SonarQube cognitive complexity $\le 15$ per function/method.
- **Guard Clauses**: Keep the happy path left-aligned using early returns. Avoid nested `if/else` ladders (3+ levels forbidden). Decompose branching into focused private helper functions.
- **File Size Discipline**: Target files $\le 300$ LoC (modularize files $>400$ LoC into focused files or subpackages).
- **Dependency Injection**: Use Uber Fx (`go.uber.org/fx`) in `internal/app/` for clean wiring. Usecases and handlers must never perform defensive `nil` checks on injected dependencies—fail fast during startup container initialization.

### E. Error Handling
- **Wrap Errors with `%w`**: Always provide caller context: `fmt.Errorf("receiver.MethodName: %w", err)` or `fmt.Errorf("op: %w", err)`.
- **Error Inspection**: Use `errors.Is(err, target)` for sentinels and `errors.As(err, &target)` for custom types. Never rely on `strings.Contains(err.Error(), ...)`.
- **Zero Panic Policy**: No `panic()` in handlers, services, or proxy execution. Recover gracefully and emit appropriate HTTP/SSE error payloads.

### F. Dependencies & Portability

The build ships one binary per target from pure Go source. That guarantee is the
only thing that constrains a dependency here — not its size, and not how heavy it
looks. A large pure-Go library is fine; a small one that needs cgo is not.

- **A new dependency is allowed. Do not refuse one on the grounds that it looks heavy.** Judge it by the two conditions below, not by its import graph or download size. Opaque or heavyweight is a reason to measure the cost and say so; it is not a reason to declare the approach impossible.
- **The two conditions are mandatory and both are cheap to check. Run them before proposing the dependency, not after:**
  1. **Portability — the whole module, every target, cgo off.** The guarantee is per *package*, not per *binary*: `CROSS_TARGETS` publishes `./cmd/9router-go/`, but a `go.mod` change can break a package that only the release binary does not import (`cmd/9router-tray`, `internal/tray`, `internal/dbtest`, `tools/sitegen`, …). The check must cover the **module**, not the release binary.
     **The local check is `make dep-check`** — compile-free, seconds, and it catches the two breakages a dependency actually introduces:
     ```bash
     make dep-check
     ```
     It resolves every package of the module against every `CROSS_TARGETS` pair with `CGO_ENABLED=0`, using `go list`, so a package with no files for that target fails the check. That covers both a dependency that ships files for only some platforms, and a dependency that needs cgo and has no `!cgo` stub (with cgo off, a cgo-only package has no files for the target at all). A cgo package that *does* have a `!cgo` stub is portable by design and is correctly not reported.
     **The authoritative check is CI's `portability` job**, which compiles the whole module for every target (`make cross-check`) — it sees type errors and incompatible APIs, which no compile-free check can. Read the target list from the `Makefile` rather than restating it, so a target added there cannot be forgotten:
     ```bash
     # what CI runs; not a local step (§4.I)
     make cross-check
     ```
     `go build -o /dev/null ./...` compiles every package in the module and fails on the first one that does not compile for that target — the multi-package `-o /dev/null` form still reports compile errors and still exits non-zero. The module has 88 packages; `./cmd/9router-go/` alone pulls 692 (its own transitive closure), which is why this costs 20+ minutes and why the local check is the compile-free one.
     Both need `web/dist` to exist first (`make web-build`), because `web/embed.go` is a `//go:embed all:dist` directive — a fresh clone fails here for that reason and not for portability.
  2. **A coherent module graph.** `go mod tidy` leaves `go.mod` unchanged, and a module the repository actually imports is listed as a **direct** require rather than `// indirect`.
- **Never claim a library cannot be used without building it.** A statement about *build* behaviour costs one command to verify, so verify it. An unverified "this is impossible here" is the expensive mistake: it discards a working approach, and the redesign that follows is paid for by everyone who later has to work around its absence.
- **State the cost you measured rather than the cost you assumed.** When an approach has a heavier and a lighter variant, name both and their measured difference — binary size, module count, or both — so the choice is made on a number. Prefer the lighter variant when it meets the requirement; take the heavier one when the requirement genuinely needs what it adds, and say which requirement that is.
- **Forbidden regardless of size:**
  - Any library requiring cgo. It ends the `CGO_ENABLED=0` guarantee for every target at once.
  - Build tags or platform-specific files that break any target in `CROSS_TARGETS`. These turn a single portable binary into a per-platform build, which is the one property this pipeline exists to keep.


### G. Deployment Target: Small Hardware

The gateway is expected to serve from a **1 vCPU box with a small memory ceiling** — an operator's router, a Raspberry Pi, or the cheapest VPS they own. That is why §4.A–§4.F read the way they do: stream instead of buffering, bound every cache and goroutine, reuse the pooled `http.Client`. Code can be correct and still be a regression here.

- **A change that measurably raises steady RSS or per-request CPU on that box is a regression**, even when every test passes and the wire contract is unchanged. Measure the real binary on a real request path before and after, and put the number in the PR.
- **Bound everything that grows.** A cache needs a size or a TTL, per-connection state needs a lifetime, and a goroutine per request needs a reason to exist. An unbounded map keyed by a client-supplied value is a memory leak with a schedule.
- **Take the smaller mechanism when both meet the requirement** — a slice over a map, a counter over a histogram, `json.RawMessage` over `map[string]any` on a hot path. When the heavier one is genuinely needed, say which requirement needs it.

### H. Dual-Engine Database Compatibility (STRICTLY MANDATORY)

SQLite is the zero-config default; PostgreSQL is an opt-in backend selected by
a `postgres://` / `postgresql://` `DATABASE_URL` and driven through the same
`database/sql` API. They are **one logical schema**, so every schema or query
change must hold on both engines.

- **A new table, column, index, or constraint must land on both engines in the same PR.** The SQLite declarations live in `coreSchema()` and `keiRouterTables` (`internal/db/schema.go`); the PG declarations live in `postgresTables` (`internal/db/schema_postgres.go`). Adding to only one side is a blocker, not a follow-up: the engine missing the table/column fails at runtime while the other passes CI. Prefer one canonical declaration rendered per engine; if a PR keeps two lists, it must add a parity test comparing table names and column names (case-insensitive) and failing on drift. `portable_sql_test.go` only rejects forbidden SQL constructs; it is **not** a parity gate.
- **Type mapping is explicit and travels with the schema change**: `INTEGER PRIMARY KEY AUTOINCREMENT` → `BIGINT GENERATED ALWAYS AS IDENTITY`, 0/1 `INTEGER` flags → `BOOLEAN`, `BLOB` → `BYTEA`, timestamps stay `TEXT` in v1. A new type, generated column, or engine-specific constraint needs a declared mapping on both sides plus a note in the `.changes/` fragment (§7.6).
- **Keep query text engine-neutral.** `?` placeholders are translated centrally by the pgx rebind connector; never hand-rebind at call sites. SQLite-only functions (`json_extract`, `json_set`, `json_valid`, `json()`, `json_array`, `datetime('now')`) need either a PG compatibility function with the **same name and semantics** or an explicit engine guard. `PRAGMA` and other maintenance statements cannot be shimmed — guard them with `engineOf(db)` / `CurrentEngine()` or use the PG equivalent (`ANALYZE`, `pg_total_relation_size`).
- **A shim is done only when it is proven equal.** Add differential tests that run the exact production expressions on SQLite and PG16 and compare values, including JSON array paths (`$.a[0].b`), JSON `null` vs SQL `NULL`, type coercion, and reserved keywords. Quote reserved identifiers in `CREATE FUNCTION` (`"json_array"`); unquoted calls still resolve after that. Green SQLite-only CI is not evidence for the PG path.
- **CI must exercise PG, not just build it.** Any PR touching `internal/db` or `internal/dbmigrate` must pass a PG16 smoke job: boot with `DATABASE_URL`, run schema bootstrap, execute the shim expressions used in production, and complete an export/import round-trip. The SQLite suite staying green does not satisfy this.
- **Reviewers:** before approving, verify both schema lists, the parity test, and the PG smoke result. A missing side, a missing differential test, or a missing PG smoke job is a blocker.

### I. Where Compilation Happens: Local vs. CI (MANDATORY)

**The rule: local development compiles for the host OS only. Cross-platform compilation is CI's job, and CI already does it on every PR.**

This is not a preference about taste; it is a measured cost. On the reference dev box (4 vCPU, 11 GB RAM, go1.27.4, `CGO_ENABLED=0`, `GOAMD64=v1`):

| Command | Cold build cache | Warm build cache |
|---|---|---|
| `make cross` (8 binaries, 6 targets + tray + noavx) | **18m06s** | 42s |
| `make -j4 cross` | 14m20s | — |
| one target (`GOOS=windows GOARCH=amd64 go build ./cmd/9router-go/`) | 98s | 0.5s |
| one target, full rebuild (`-a`) | 158s | — |
| `go build ./...` for one foreign target | 186s | 59s |
| `go vet ./...` (host) | 276s | 127s |
| `go test -run XXX_NONE ./...` (compile only) | 306s | — |

Three findings drive the policy:

1. **The dependency closure, not the binary, is the cost.** `cmd/9router-go` pulls **692 packages**; the module has 88. Every distinct `GOOS/GOARCH` compiles all of them from scratch, because Go's build cache is keyed per target. `make cross` therefore pays the closure eight times.
2. **PGO invalidates the whole closure per target.** `cmd/9router-go/default.pgo` is applied by default. A cold build with PGO took **233s**; the same build with `-pgo=off` took **89s**. The PGO-instrumented dependency artifacts are not reusable by a non-PGO build (the second build did not drop to ~3s), so PGO does not just slow the main package down — it makes every target's dependency tree a from-scratch compile.
3. **Unbounded parallelism makes it worse, not better.** `make cross` runs `make -j` with no job limit, so seven `go build` invocations each spawn up to four compiler processes: ~28 processes on 4 cores and 11 GB, with swap pressure. `-j4` was 21% faster than unbounded.

**What this means in practice:**

- **Do NOT run `make cross` locally as a development step.** It is a release-path command. Run it only when the task is explicitly about the release artifacts themselves.
- **Do NOT run `make cross` or `make cross-check` locally as a prerequisite.** CI's `portability` job runs the sweep on every PR (see §4.F condition 1 for the two levels, and §8 for the `make dep-check` shortcut). A red `portability` job in CI is the portability verdict; a red `cross` job is the release-artifact verdict.
- **What you DO run locally**, and what is expected to be green before a PR is opened:
  ```bash
  make build          # host binary (linux/amd64) — the ordinary compile
  rtk go test ./...   # unit tests on the host
  make vet-svelte     # after a web change
  ```
  `make build` compiles for the host OS with the same `CGO_ENABLED=0` / `GOAMD64=v1` settings the release targets use, so a host build is a real portability smoke test of the host target — it is not a weaker check than a cross build of the host target, it is the same build with a different output path.
- **A change that plausibly breaks another platform is still not a local cross build.** The class of bug the `portability` job exists for is a build tag, a `syscall`, a cgo dependency, or a `GOOS`-conditional file that compiles on the host and not elsewhere. Those are found by CI, which runs the same command on every PR, and they are found there on the PR that introduces them — which is exactly when you want to learn about them. A local pre-flight of the same loop costs 20+ minutes and finds the same thing earlier on a machine the contributor has to keep free for the rest of the day.
- **The one exception: a `go.mod` / dependency change.** Then the portability question changes *what you write* — a dependency that needs cgo, or that ships files for only some platforms, breaks the "single portable binary" guarantee at once. Run **`make dep-check`** (§4.F condition 1): it resolves every package of the module against every `CROSS_TARGETS` pair with cgo off, and it is **compile-free**, so it costs seconds instead of the 20+ minutes `make cross-check` spends recompiling the 692-package closure per target. Measured cold, side by side on the reference box: `dep-check` **8.9s**, `cross-check` **20m34s**. What `dep-check` cannot see is a *type* error or an incompatible API — that is what CI's `portability` job proves, on the PR.

**What CI does, so nothing is lost by not doing it locally** (`.github/workflows/ci.yml`):

| Job | What it proves | Runs on |
|---|---|---|
| `test` | `go test ./... -v` with coverage (`-covermode=atomic -coverpkg=./...`, gate vs `.github/coverage-baseline.txt`), host binary builds with PGO asserted. Static analysis (`go vet` included) is the `lint` job's govet — no separate vet step here | every PR |
| `e2e` | dashboard E2E in real Chromium against the built binary, sharded 4-way (`bun test --shard=K/4`) | every PR |
| `cross` | `make cross` — all eight release artifacts — then `file`-asserts each artifact's architecture and verifies `SHA256SUMS.txt` | every PR |
| `portability` | `make cross-check` — the whole-module portability sweep for every `CROSS_TARGETS` pair (§4.F condition 1) | every PR |
| `windows-service` | `internal/service` tests and the tray binary, on a real Windows runner | every PR |
| `race` | `-race` on the packages a PR changes; full `./...` on push to `main` and nightly | every PR |
| `integration`, `docker` | the runtime contracts | every PR |

The `cross` + `portability` jobs are not a lighter gate than the old local loop: `cross` runs the same `make cross` the release runs, and `portability` compiles the **whole module** for every target, which is strictly more than the old `./cmd/9router-go/` loop. The difference is only *where the minutes are spent* — and, since 2026-12-12, that they run in parallel instead of serially on one runner.

**Do not "optimize" the local workflow by skipping the host build.** `make build` is the compile that matters for development, and it is the one that stays.

---

## 5. Idiomatic Go Unit Testing Convention (`testing.T`)

All unit tests in this repository **MUST** use Go's standard library `testing` package (`testing.T`). Do **NOT** introduce heavy external BDD test frameworks (such as Ginkgo/Gomega or testify suite) to keep `go.mod` clean, compilation fast, and the test suite unified across all packages.

This rule is about test *style*, not about dependencies in general: it forbids adopting a BDD framework as the way tests are written, and says nothing against a new runtime dependency that satisfies §4.F. The two sections do not conflict — §4.F governs what may enter `go.mod`, this one governs how tests are shaped once it has.

### A. Table-Driven Tests Pattern
For functions with multiple inputs, edge cases, or status transformations, always structure tests using table-driven tests:

```go
func TestResolveModelAlias(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
		wantErr  bool
	}{
		{
			name:     "resolves known alias",
			input:    "cbcn",
			expected: "codebuddy-cn",
			wantErr:  false,
		},
		{
			name:     "canonical id passes through",
			input:    "openai",
			expected: "openai",
			wantErr:  false,
		},
		{
			name:     "unknown alias returns error",
			input:    "unknown-xyz",
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveModelAlias(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ResolveModelAlias() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.expected {
				t.Errorf("ResolveModelAlias() = %q, want %q", got, tt.expected)
			}
		})
	}
}
```

### B. HTTP Handler Testing (`httptest`)
Use `net/http/httptest` (`httptest.NewRecorder()`, `httptest.NewRequest()`, and `httptest.NewServer()`) for testing endpoints, SSE streams, middleware, and reverse proxy forwarding:
- Verify HTTP response status codes: `if rec.Code != http.StatusOK { t.Fatalf(...) }`.
- Verify response headers (e.g. `Content-Type: text/event-stream`).
- Inspect response body or unmarshal JSON into typed structs rather than `map[string]any`.

### C. Testing Best Practices
1. **Meaningful Subtest Names**: Use clear `t.Run("describes behavior/condition", ...)` naming.
2. **Fail Fast vs Accumulate**:
   - Use `t.Fatalf()` when a failure invalidates subsequent checks (e.g. nil pointer, unexpected error, failed setup).
   - Use `t.Errorf()` when verifying independent fields of a struct.
3. **No External Network Dependencies in Unit Tests**:
   - Use `httptest.NewServer` or mock clients to simulate upstream LLM providers and OAuth endpoints.
   - Tag live/upstream-dependent network tests clearly (e.g. `live_e2e_test.go` or guard with env checks) so that standard unit tests pass completely offline.
4. **Deterministic & Isolated**:
   - Tests must clean up temporary database files or use in-memory SQLite (`:memory:`) where applicable.
5. **An existing assertion is a contract; rewriting it to match the new code is not verification.**
   - When a PR removes or changes an assertion in an existing test, it is changing a contract the old test pinned. That is only acceptable when the PR **states which contract changed and why**, with a source of truth (an upstream merged commit, a cited issue, or a live reproduction that disproves the old expectation). A PR body that says "tests updated" is not a justification.
   - A test that only asserts the *new* behaviour is a recording of the new behaviour, not proof that the old behaviour was correct. Keep a failing-on-base check for the regression whenever a prior contract is replaced: before the fix, the new assertion must fail; after it, it must pass. Show both in the PR.
   - Deleting a test that asserted a still-valid contract is a regression hidden behind a green suite. Reviewers must ask why the old expectation was wrong, not accept "the behavior changed". `TestApplyOpenAIKeepsAuto` → `TestApplyOpenAIResolvesAutoToHigh` in PR #1106 is the acceptable shape: upstream PR #5603 was cited as the reason the literal `auto` was the bug.

### D. Feature Integration Tests (`internal/integration`, `integration` build tag)

Unit tests call handlers directly or mount a hand-built router, so they cannot see a regression in the wiring production actually uses. The suite in `internal/integration/` closes that gap: it boots `app.ProvideRouter` (the real middleware stack and route table) on a real HTTP listener against a temporary SQLite database, with every provider call intercepted by a fake `httptest` upstream seeded through `providerConnections.data.baseUrl`. `internal/integration/bootfx/` boots the full fx graph — `DatabaseModule` and `ServerModule` included — once, in its own test binary.

1. **Run them with `make test-integration`** (or `go test -tags=integration ./internal/integration/...`). The tag keeps `go test ./...` fast; the CI `integration` job runs the suite on every PR, so a regression in routing, auth, account rotation, or usage accounting fails on the PR that introduces it instead of on a user's next request. `-race` on that job is conditional since 2026-12-12: a PR gets it only when the diff touches a concurrency-critical package (`internal/handlers/chat`, `internal/proxy`, `internal/middleware`, `internal/usagetracker`, `internal/modelbreaker`, `internal/resilience`); measured, the flag alone multiplies the suite ~15x (0.08s → 1.18s on the same test), so the unconditional form cost 435s of a PR that often changed no concurrent code. Push to `main` and nightly always race. Locally, `make test-integration` still races.
2. **Use the harness helpers, never raw setup.** `newProviderEnv(t)` is the common fixture: an `Env` with one DeepSeek connection aimed at a fake upstream. `newEnv(t)` is the bare gateway. Both open the database, apply the real schema bootstrap, and seed a client API key; `newEnv` also pins the token savers off so upstream payloads stay comparable byte for byte. Add connections with `env.AddConnection(t, ...)` and combos with `env.AddCombo(t, ...)`.
3. **Every helper takes the running test as its first argument.** `Env` holds no `*testing.T`: capturing the parent would make a failing `t.Run` call `FailNow` on the parent from the subtest's goroutine, which the `testing` package reports as "subtest may have called FailNow on a parent test" and attributes to the wrong line.
4. **Never let a test reach the network.** A provider must be an `env.NewUpstream(t, ...)` fake, and the fake must assert what the gateway sent (`upstream.Last(t).Model(t)`, `.Header`). `AddConnection` reads the stored row back and fails when the fake URL did not persist, because an empty `data.baseUrl` falls through to the real provider URL from `providers.KnownProviders`. No real provider credential may be required for the suite to pass.
5. **Do not boot `app.DatabaseModule` outside `bootfx/`, and boot it only once there.** `db.InitGlobalDatabase` is a process-wide `sync.Once` and `fxApp.Stop()` closes that handle for good, so a second boot in the same binary would reuse a closed database and an already-cancelled shutdown context.
6. **Assert observable behaviour, not wiring.** A useful case pins a contract a client depends on (the status a client sees, the model the provider receives, the row written to `usageHistory`). Testing that a route exists, or that a handler forwards to itself, proves nothing. When a subtest looks for one row in a listed collection, select it by id and fail when it is absent — a loop that only errors on a match passes vacuously when the list comes back empty.

---

## 6. Frontend Engineering & Svelte 5 Standards (`web/`)

The dashboard UI in `web/` is built with **Svelte 5 + Vite 8 + TypeScript + Tailwind CSS**, compiled to `web/dist`, and embedded directly into the Go binary via `embed.go` (`//go:embed all:dist`).

> **Upstream Parity Notice**: While upstream `9router` uses Next.js 16 and React 19 (`useState`, `useEffect`, JSX), `9router-go` uses **Svelte 5**. All UI features, views, and modals from upstream must be ported to idiomatic Svelte 5.

### A. Svelte 5 Runes (STRICTLY MANDATORY)
Always write modern Svelte 5 code using Runes. **Never use legacy Svelte 3/4 syntax.**

1. **Component Props (`$props`)**:
   - Define an explicit TypeScript `interface Props { ... }` or inline type.
   - Use `$props()` to destructure with defaults:
     ```svelte
     <script lang="ts">
       interface Props {
         title: string
         isOpen?: boolean
         count?: number
         onClose?: () => void
       }

       let {
         title,
         isOpen = false,
         count = 0,
         onClose = () => {},
       }: Props = $props()
     </script>
     ```
   - Use `$bindable()` for two-way bound props: `let { activeTab = $bindable('endpoint') } = $props()`.
   - ❌ **Forbidden**: `export let title = ''` (legacy Svelte 3/4 syntax).

2. **Reactivity (`$state`, `$derived`, `$effect`)**:
   - **State**: Use `$state(initialValue)` for local reactive variables: `let loading = $state(false)`.
   - **Derived Values**: Use `$derived(expression)` instead of legacy `$:` labels:
     ```svelte
     let filteredItems = $derived(
       items.filter(i => i.name.toLowerCase().includes(search.toLowerCase()))
     )
     ```
   - **Side Effects**: Use `$effect(() => { ... })` instead of legacy `$:` reactive statements:
     ```svelte
     $effect(() => {
       if (isOpen) {
         loadData()
       }
     })
     ```

3. **Snippets over Slots (`Snippet` & `{@render}`)**:
   - Use Svelte 5 snippets for slot content:
     ```svelte
     <script lang="ts">
       import type { Snippet } from 'svelte'
       let { children, footer }: { children?: Snippet; footer?: Snippet } = $props()
     </script>

     <div class="content">{@render children?.()}</div>
     {#if footer}<div class="footer">{@render footer()}</div>{/if}
     ```
   - ❌ **Forbidden**: `<slot />` or `<slot name="footer" />`.

4. **Modern Event Handlers**:
   - Use lowercase HTML event attributes: `onclick={handleClick}`, `onkeydown={handleKeyDown}`, `onchange={handleChange}`.
   - ❌ **Forbidden**: `on:click={handleClick}` (legacy Svelte 3/4 syntax).

---

### B. Upstream React 19 $\rightarrow$ Svelte 5 Porting Matrix

| Upstream Next.js / React 19 | 9router-go Svelte 5 Equivalent |
| :--- | :--- |
| `useState(initial)` | `let val = $state(initial)` |
| `useMemo(() => compute(x), [x])` | `let computed = $derived(compute(x))` |
| `useEffect(() => { ... }, [deps])` | `$effect(() => { ... })` |
| `const ref = useRef(null)` | `let el = $state<HTMLElement \| null>(null); <div bind:this={el}>` |
| `{condition && <Component />}` | `{#if condition}<Component />{/if}` |
| `{items.map(item => <Row key={item.id} />)}` | `{#each items as item (item.id)}<Row {item} />{/each}` (always key with `(item.id)`) |
| `value={val} onChange={e => setVal(e.target.value)}` | `bind:value={val}` |
| `props.children` | `{@render children?.()}` |

---

### C. Design Tokens & Styling (Tailwind CSS)

Always use the established design tokens defined in `web/src/index.css` for consistent appearance across light and dark themes:

- **Brand (Terracotta)**: `bg-brand-500`, `text-brand-500`, `bg-primary`, `text-primary`, `hover:bg-primary-hover` (`#e56a4a`).
- **Surfaces**: `bg-surface`, `bg-surface-2`, `bg-surface-3`, `bg-sidebar`.
- **Borders**: `border-border`, `border-border-subtle`.
- **Text**: `text-text-main`, `text-text-muted`, `text-text-subtle`.
- **Radii**: `rounded-[10px]`, `rounded-[14px]`, `rounded-2xl`.
- **Shadows**: `shadow-[var(--shadow-warm)]`, `shadow-[var(--shadow-elev)]`.
- **Icons**:
  - Google Material Symbols: `<span class="material-symbols-outlined text-[18px]">icon_name</span>`
  - Lucide Svelte: `import { IconName } from 'lucide-svelte'; <IconName size={18} />`

---

### D. API Integration & Routing

1. **Centralized API Client**:
   - All HTTP requests to backend endpoints must go through `web/src/api/client.ts` (`api.getConnections()`, `api.getCombos()`, `api.getSystemVersion()`, etc.).
   - Define strongly typed TypeScript interfaces in `client.ts` or view-specific `types.ts`.
2. **Single Page Routing**:
   - Navigation tabs are managed via `web/src/lib/router.ts` (`ActiveTab` and `TAB_ROUTES`).
   - Modal dialogs should handle `Escape` key and click-outside backdrop dismissals.


### E. Svelte Type-Checking (`make vet-svelte`)

`tsconfig.app.json` includes `src`, but **`tsc` cannot parse `.svelte` files at all** — every Svelte `<script lang="ts">` block in this repo went untyped. The consequence is concrete: `bun run build`, `oxlint`, and `vite build` all report success for a component that calls a function it never imported, and the failure only appears when the code runs — a `ReferenceError` in the browser, after the button was clicked. That shipped in `QuotaTrackerView.svelte:300` (commit `3525284c` renamed the mint to `newResetCreditIdempotencyKey` and updated only the import) and was found by a user, not by CI.

`svelte-check` closes the hole but reports ~92 pre-existing type errors, so it runs as a **ratchet** (`web/scripts/svelte-check-ratchet.ts`) rather than a hard gate:

1. **Unresolved identifiers fail the build outright** — `Cannot find name`, `Cannot find module`, missing exports. These are the fatal class: each one is a `ReferenceError` waiting for a user click, and unlike a stylistic type mismatch they take a whole feature down.
2. **Total error count is pinned** in `web/scripts/svelte-check-baseline.json` and may only shrink. Every new type error fails the build.

Run it on any frontend change. When the count legitimately drops:

```bash
cd web && bun run ratchet:svelte -- --update
```

Never widen the baseline to make a failure disappear — fix the error, or split the PR and land the debt reduction on its own. The `--tsconfig tsconfig.app.json` flag is mandatory: the default resolves `tsconfig.json`, which has `files: []`, and silently checks **zero** components.


### F. Client Weight Budget

The dashboard is embedded in the binary and served by the same small box, usually to a phone. Weight is a review criterion here, not a matter of taste. Note the axis: §4.F governs what may enter `go.mod`, this governs what ships to the browser.

Measured on `main` + the first-paint work, 2026-10-21 (`cd web && bun run build`, then `du -sh dist`):

- `dist/` total: **4.6 MB**
- JS bundle: 1.2 MB raw / **232 KB brotli** · CSS: 115 KB raw / **15 KB brotli** · Material Symbols woff2: **349 KB** · `dist/providers` artwork: 2.2 MB (only the views that render it)
- The `.br`/`.gz` siblings are pre-compressed build output, not extra weight on the wire — see §6.G

- **Report the numbers for a UI change**: `bun run build`, then `du -sh dist` and the largest files. A few percent of drift is noise; a larger jump needs a reason in the PR.
- **A new runtime dependency has to pay for itself.** Icon packs, chart libraries, date/utility bundles and animation frameworks are the usual offenders. State what it buys and what it adds.
- **Costs that never appear in the bundle still count on this box**: an animation or transition on a list that can hold hundreds of rows, a poll faster than the data changes, an unbounded client-side array, one DOM node per data point, `backdrop-filter` or a large blur inside a scrolling container, and per-frame JS on a view that stays open.
- **A visual addition that costs measurably more than it gives may be refused, with the measured reason attached** — name the asset or the per-frame cost, and what the user gets from it. The build output is the measurement; "it is only a small card" is not.


### G. First-Paint Budget: Origin, Fonts, Compression

§6.F is about what the bundle weighs. This is about what the browser has to do to *show* it, and it exists because a dashboard that took 21 seconds to appear on a first visit was shipped and nobody measured it.

The symptom is the `Connecting to 9router-go Localhost Gateway (:20130)...` screen hanging on the first dashboard open. **Before blaming the gateway, measure the client side.** The backend is almost never the cause: every boot endpoint answers in under 5 ms. The delay is in the bytes and round trips before the app mounts.

#### G.1 No third-party origins

**The dashboard may not load any asset from a host other than the gateway.** Not fonts, not a CDN, not a script tag, not an analytics beacon. Every such origin adds a DNS lookup, a TLS handshake and a round trip on a connection the operator did not choose, and it is a dependency the gateway does not control.

This is not a hypothetical: the dashboard pulled Inter, JetBrains Mono and Material Symbols from `fonts.googleapis.com` and `fonts.gstatic.com` until 2026-10-21. Two of those were render-blocking stylesheets. With the CDN blocked or slow, the app did not mount for **21 seconds** — the browser waits for a stylesheet before it runs the script that would have drawn the page. With the CDN reachable, the load event for the same build varied between 3.2 s and 12.3 s across runs, while the self-hosted build stayed within 45 ms of itself.

- Fonts are vendored into `web/src/assets` and served from the gateway's own origin. `web/src/lib/self-hosted-fonts.test.ts` fails the build if a font-CDN URL comes back.
- `font-display: swap` for text fonts, so a slow font never hides content. `font-display: block` for the icon font, because an icon drawn in the fallback face is a *wrong* glyph, and a row of wrong glyphs is worse than a row of blanks.

#### G.2 Instance the icon font, do not ship it raw

The Material Symbols variable font ships every glyph the family defines on every axis, live: **3.9 MB**. The dashboard draws a few hundred of them.

`bun run vendor:fonts` (`web/scripts/vendor-fonts.ts`) writes an instanced copy to `web/src/assets/material-symbols-outlined.woff2`: the axes the stylesheet pins anyway are pinned (`wght` 400, `GRAD` 0, `opsz` 24), `FILL` keeps its full 0..1 range because the sidebar flips it, and **every glyph is kept** — 3.9 MB → **349 KB**, and an icon name added to the catalog tomorrow still renders instead of showing as tofu.

- The file is committed and the generator is deterministic; CI never runs it.
- `web/src/lib/icon-font-budget.test.ts` pins the size budget.
- **Keep every glyph.** Subsetting to the icons in use today is smaller and breaks silently the first time someone adds an icon — the failure is a blank square, and nothing in the build catches it.

#### G.3 Serve the bundle compressed

The embedded asset handler serves what it embeds. `web/scripts/precompress.ts` writes a `.br` and a `.gz` sibling next to every compressible file, and `web/embed.go` picks the best variant the client's `Accept-Encoding` allows.

- **Compress at build time, not at request time.** The gateway runs on a 1 vCPU box and already spends its CPU streaming LLM responses; the bundle never changes between releases, so per-request compression buys nothing the build-time variant did not.
- **The pre-compression runs as part of `bun run build`**, not as a separate step someone has to remember. `vite build` clears `dist`, so a build that skips the compression leaves the gateway embedding an uncompressed bundle — the handler still works (it falls back to the original file), which is exactly why the omission is invisible until the transfer is measured. `web/embed_compression_test.go` pins the variants' existence so the omission fails the build instead.
- Brotli is preferred over gzip **on a quality tie** — Chrome sends `gzip, deflate, br` with no `q` values, and header order says nothing about preference. On the current bundle: 1200 KB → 232 KB (brotli) / 306 KB (gzip).
- **`Vary: Accept-Encoding` belongs on every negotiated response**, not only on the compressed one. The identity body and the compressed body are different bytes for the same URL; a shared cache that stored one and handed it to a client that asked for the other breaks the page.
- **A compressed variant must never be larger than the original.** The handler prefers the compressed variant whenever the client accepts it, so a variant that grew makes the client download *more* bytes than the identity body. The compressor skips a file whose variant is not smaller.
- The response must carry a `Content-Length` — `http.ServeContent` refuses to set one on a response with a `Content-Encoding`, which leaves the response chunked.
- A missing compression variant must fall back to the original file, never fail the request.
- **Replacing a stdlib handler means auditing what it did for you.** Swapping `http.FileServer` for a plain write silently dropped range support: a client asking for part of a file got the whole file with a 200, and one asking past the end got a 200 instead of a 416. The body goes through `http.ServeContent`, handed the variant's own size so a range resolves against the bytes that are on the wire.
- **Never write a stub over a built file.** The lint recipe (`mkdir -p web/dist && printf '<!doctype html>' > web/dist/index.html`) exists because `//go:embed` needs *something* to embed. Run it only when there is no build — overwriting a built `index.html` leaves its `.br` variant describing the old document, and the gateway prefers that variant.

#### G.4 Measure the first paint, not just the build

`bun run build` and `du -sh dist` say nothing about what the browser experiences. Measure the open in a real browser against a running gateway, with a **fresh context per run** (no service worker, no HTTP cache, no storage) — otherwise the second run measures the cache, not the fix.

```bash
cd web && bun run build && cd ..
# boot the gateway, then: fresh context, cache disabled, record the load event
# and the bytes actually transferred (not the decoded sizes).
```

Report three numbers: **bytes transferred**, **request count**, **load event**. The load-event spread across runs matters more than the median — the CDN-backed build varied between 3.2 s and 12.3 s, while the self-hosted build stayed within 45 ms of itself.

#### G.5 The boot screen must not be the only thing the user sees

The `Connecting to 9router-go Localhost Gateway (:20130)...` spinner is a **full-screen gate**: it replaces the whole dashboard until every boot request resolves. Two consequences to keep in mind when touching it:

- It is the first thing an operator sees when something is wrong, so it must not become a *slower* way to find out what is wrong.
- It is a symptom, not a diagnosis. The message names the gateway, so an operator blames the gateway — when the cause was the browser's download. Do not "fix" a slow dashboard by making the spinner more informative; measure where the time goes first.

The screen stays for as long as the boot requests take, and the boot requests are `Promise.all`-ed, so it is bounded by the slowest one — but only once the *bundle* has loaded. The bundle is the long pole.

---

### H. Live UI Regression Gate (`web/e2e/` — MANDATORY for behaviour changes)

A change to what the dashboard **shows, copies, submits, or names** is not verified by a unit test, a screenshot of one state, or a green type-check. Those gates read source or assert a helper; they never render the component in a browser. The regression this rule exists for shipped in PR #1259 (`929acc66`): `copyModelId()` was switched to a helper that returned the raw provider id for every registered provider, so the button produced `opencode/<model>` where the gateway serves `oc/<model>`. `bun test src scripts` stayed green, the ratchet stayed green, the PR carried screenshots — of a *different* part of the same page. Only a live browser could have caught it.

1. **Any PR that changes a user-visible string, a value handed to the clipboard, a form submission, or the rendering of a list item MUST add or update a test in `web/e2e/`** that drives the real gateway binary in Chromium (`startDashboard` in `web/e2e/harness.ts`) and asserts the observable result — the rendered text, the clipboard contents, the submitted request. A source-scanning unit test (`iconGlyphText.test.ts`, `providerDisplayPrefix.test.ts`) is a useful fast companion, never the gate itself.
2. **Prove the test fails on the base.** Before the fix, revert only the line(s) under change in a scratch worktree, rebuild the bundle and binary, and run the new e2e test: it must fail. Then restore the fix and show it pass. Both results belong in the PR body. A newly added test that passes on base proves nothing about the change.
3. **Screenshots must capture the element that changed**, not just the surrounding view. Capture before and after from the same route and viewport, element-scoped where possible (`Page.captureScreenshot` with a clip around the changed element), and attach both to the PR. A screenshot of a sibling component does not discharge this rule.
4. **Keep the display value and the storage key separate.** Upstream holds them in two variables (`providerDisplayAlias` for what the operator sees and copies, `providerStorageAlias` for the key rows are saved under — `providers/[id]/page.js:194-219`). Conflating them is what made the copy button emit an unroutable id. When a PR touches either alias, the e2e test must assert the copied value resolves through the gateway's alias map, not just that it "looks right" on screen.
5. **A changed unit test is a question, not an answer.** Reviewers must ask why an old expectation was removed before approving; see §5.C.5. Green CI after a test edit is not evidence that the behaviour stayed correct.

Run the suite with `cd web && bun run e2e` (needs a built `9router-go` at the repo root). CI runs it in the `e2e` job on every PR, sharded 4-way (`bun test e2e/ --shard=K/4`): each shard is its own runner, which is why the hardcoded per-file ports in `startDashboard(...)` calls cannot collide there (in-runner `--parallel` would collide — two file pairs share ports 20421/20431). Locally, `bun run e2e` still runs the whole suite serially.

---

## 7. Upstream Sync Workflow (Step-by-Step)

When tasked with syncing a feature, bugfix, or provider from upstream:

1. **Investigate Upstream (Merged Code Only)**:
   - Verify that the commit or feature is **already merged into upstream's main branch** (`git -C /Users/luqmannul.hakim/htdocs/9router branch --contains <commit>`). Never sync from open PRs, draft PRs, or open proposal issues (§1).
   ```bash
   # Check recent upstream commits on main
   git -C /Users/luqmannul.hakim/htdocs/9router log -n 5 --oneline
   # Inspect specific upstream file or test
   cat /Users/luqmannul.hakim/htdocs/9router/open-sse/...
   ```
2. **Locate Equivalent Component**:
   - Backend: Use the **Architecture & Codebase Mapping** table in Section 2 (`internal/...`).
   - Frontend: Identify matching page/component in `web/src/components/...`.
3. **Design for Go & Svelte 5**:
   - Backend: Plan Go-specific optimizations (streaming buffers, strong types, mutexes, singleflight).
   - Frontend: Convert React logic into Svelte 5 runes (`$state`, `$derived`, `$effect`, `bind:value`).
4. **Implement & Test**:
   - Backend: Write code in `internal/...` and unit tests in `*_test.go` (table-driven tests using `testing.T`).
   - **Provider/model add or update**: run the §3.E capability & context-window
     parity gate — verify the resolved `ContextWindow`/`MaxOutput` against the
     provider's feed / models.dev / upstream tables, sweep the catalog, and pin a
     regression test. A floor value where a real window exists is not done.
   - Frontend: Write/update components in `web/src/`, verify `cd web && bun run build`, **and** run `make vet-svelte`.
     `tsc -b` cannot read `.svelte` files, so a Svelte script block calling a function it never imported compiles, lints and bundles clean, then throws a `ReferenceError` the first time a user clicks it (issue #130). `make vet-svelte` is the only gate that sees that class of bug.
5. **Verify**:
   ```bash
   rtk go test ./...
   make build
   # Cross-platform compilation is CI's job, not a local step (§4.I). The
   # `cross` and `portability` CI jobs run `make cross` and the
   # whole-module portability sweep in parallel on every PR. Do NOT run
   # `make cross` or `make cross-check` locally as a prerequisite — it
   # costs 20+ minutes and CI already proves it on the PR that
   # introduces the change.
   #
   # The one exception: a change to go.mod / a new dependency. Then the
   # portability answer changes what you write, so run the compile-free
   # local check (§4.F condition 1) — seconds, not minutes:
   #
   #   make dep-check
   #
   # It catches a dependency that needs cgo, or that ships files for only
   # some platforms. A type error or an incompatible API is invisible to
   # it — CI's `portability` job proves that, on the PR.
   make vet-svelte   # svelte-check ratchet — see §6.E
   # A UI change also has to clear the first-paint budget (§6.G): the bundle
   # must come from the gateway's own origin, the icon font must stay
   # instanced, and the assets must be served compressed. `go test ./web/...`
   # and `bun test src scripts` cover the contract; the numbers in the PR
   # body come from a browser measurement, not from `du -sh dist`.
   go test ./web/...
   # A CHANGELOG.md hunk in a PR is a violation of §7.6. Both forms matter:
   # the committed range catches what was pushed, the worktree the rest.
   { rtk git diff --name-only HEAD; rtk git diff --name-only main...HEAD; \
     rtk git status --porcelain | cut -c4-; } | rtk grep -qx CHANGELOG.md \
     && echo "VIOLATION: CHANGELOG.md must not appear in a PR diff (§7.6)"
   ```
   That last check is the machine-checkable half of §7.6: it prints nothing on a
   clean PR and fails loudly the moment an entry is written to the wrong file.
6. **Update Changelog (a fragment file — NEVER edit `CHANGELOG.md`)**:
   - **Create `.changes/<pr-number>-<slug>.md`.** That is the whole step. Name
     it after the PR you are opening (e.g. `.changes/219-chat-402-model-scoped.md`).
     The file body is the entry exactly as it would have appeared under
     `## [Unreleased]`: a `###` heading plus bullets covering what changed, why,
     and how it was verified. No front matter, no wrapping heading.
   - **`CHANGELOG.md` is written by exactly one thing: `make changelog-merge`, at
     release time.** If a PR's diff contains a `CHANGELOG.md` hunk, that PR is
     wrong — move the entry into a fragment and revert the hunk. A stray edit is
     also what will re-introduce the merge conflicts described below.
   - **Why a fragment instead of a shared `[Unreleased]` section.** Every PR
     prepended its entry at the top of `## [Unreleased]`, which made those few
     lines the most contested hunk in the repository: any two PRs landing in the
     same window collided there, and `## [Unreleased]` had grown to 675 lines of
     backlog. `.gitattributes` with `merge=union` does **not** fix it here —
     this repo merges through GitHub's web merge button, which ignores merge
     drivers entirely, so no setting merged them automatically. A per-PR fragment
     is a new unique file, so two concurrent PRs never share a line and cannot
     conflict. Do not propose `merge=union` or a conflict bot as the fix again.
   - **The dashboard is unaffected.** `GET /api/changelog` assembles
     `CHANGELOG.md` plus every fragment (`internal/changelogfrag`), so an entry
     appears as soon as its PR merges — no waiting for a release. Fragments
     render newest-first by PR number, numerically.
   - **At release time only:** `make changelog-merge TAG=v<version>` after
     `scripts/bump-version.sh`. It files every fragment under
     `## [TAG] - <date>`, drops the emptied `[Unreleased]` section, and clears
     `.changes/`. Contributors do not run this per PR.
   - **The one-command release.** `./scripts/release.sh <version>` (or
     `make release VER=<version>`) chains the whole flow: bump-version.sh →
     changelog-merge (when fragments are pending) → commit `chore: bump to
     <version>` → tag `v<version>` → push branch, then the tag. The tag goes
     last because release.yml's channel gate refuses a tag whose commit does
     not carry the matching VERSION. `--dry-run` previews the plan without
     touching anything; the manual sequence above stays valid as a fallback.
   - Format reference: [`.changes/README.md`](.changes/README.md).

7. **Branch & PR Targeting (`main` ONLY — MANDATORY)**:
   - **Every pull request in this repository targets `main`.** Never open a PR
     into `dev`, and never merge into `dev`. This is the operator's standing
     decision, not a convention to weigh per-PR.
   - `dev` is the **integration** branch: work accumulates there and is merged
     onward into `main` through a single `dev` → `main` PR. It is not a merge
     target for feature branches.
   - **Branch from clean `origin/main`**, never from `dev`, a release tag, or
     another feature branch:
     ```bash
     rtk git fetch origin
     rtk git worktree add ../9router-go-<slug> -b fix/<slug> origin/main
     ```
   - Set the base explicitly, and pass the repo when creating the PR so a
     mismatched default cannot silently redirect it:
     ```bash
     gh pr create --repo luqman-v1/9router-go --base main --head fix/<slug> \
       --title "..." --body "..."
     ```
   - **A file that does not exist on `main` blocks the PR, not the branch.** If
     the code you need to fix only exists on `dev`, the PR targeting `main`
     cannot carry that fix: pointing at `main` drags every `dev` commit into
     the diff (45 commits / 169 files on the fix for the Cache Analytics 503)
     and leaves the PR `CONFLICTING`. Split instead — land the part that applies
     to `main`, and hold the rest on a branch until the `dev` → `main` PR
     lands, after which it is a one-commit cherry-pick. Say so explicitly in
     the PR body rather than quietly widening the base.
   - **Check the diff size before opening.** `gh pr view <n> --json changedFiles,
     additions` must show only the files you touched. If it shows more than
     that, the branch was cut from the wrong place — see the previous rule.
   - **`CHANGELOG.md` must not conflict, because no PR touches it.** If one does,
     the branch predates the fragment split (§7.6) or an edit slipped in: move
     that entry into a `.changes/` fragment and revert the `CHANGELOG.md` hunk.
     Never resolve an `[Unreleased]` conflict additively by hand — that is the
     manual workaround the fragments replaced.
   - **When reviewing or auditing shipped behaviour, read the fragments too.**
     `CHANGELOG.md` alone is release history: anything merged after the last tag
     lives only in `.changes/*.md`. Answering "what changed in X?" from
     `CHANGELOG.md` alone reports the previous release's fixes as if they were
     current. `GET /api/changelog` shows both, and
     `go run ./cmd/changelog-merge --tag <next> --dry-run` previews what the next
     release will contain without writing anything.

---

## 8. Daily Commands Cheat-Sheet

```bash
# Run unit tests
rtk go test ./...
rtk go test ./internal/providers/... -v

# Run the feature integration suite (real router, real DB, fake upstreams)
make test-integration
make vet-integration

# Build frontend SPA (Svelte 5 / Vite 8 via Bun). Also pre-compresses dist —
# the gateway serves the .br/.gz siblings (§6.G).
make web-build
# Or directly inside web/. `bun run build` pre-compresses too — keep it that
# way, or the gateway embeds an uncompressed bundle.
cd web && bun run build

# Regenerate the vendored fonts (§6.G). Only needed after a font dependency
# bump — the output is committed and deterministic.
cd web && bun run vendor:fonts

# Report the client weight budget (§6.F) after a UI change
cd web && bun run build && du -sh dist && find dist -type f -printf '%s %p\n' | sort -rn | head -8

# Svelte type-check ratchet (blocks unresolved identifiers, pins type debt)
make vet-svelte

# Go lint/dispatch ratchet (CI `lint` job: golangci-lint on the diff, govulncheck,
# oxlint, actionlint). golangci-lint reads source, but web/dist must exist or it
# reports `pattern dist/*: no matching files found` as a typecheck failure.
# The stub is written only when there is no build yet: overwriting a built
# index.html would leave its pre-compressed `.br` variant describing the old
# document, and the gateway prefers that variant.
[ -f web/dist/index.html ] || { mkdir -p web/dist && printf '<!doctype html>' > web/dist/index.html; }
golangci-lint run --new-from-rev="$(git merge-base origin/main HEAD)" ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
cd web && bunx oxlint --deny-warnings
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
# The full 141-finding baseline (not the diff) is printed by the same command
# with no --new-from-rev; the lint step is a ratchet, not a clean tree.

# Cross-compile check — CI's job, not a local step (§4.I).
#
# The `cross` CI job runs `make cross` (identical to the release build, then
# `file`-asserts each artifact's architecture and verifies SHA256SUMS.txt);
# the parallel `portability` job runs the whole-module sweep for every
# CROSS_TARGETS pair. Both run on every PR. Do NOT run this locally as a
# development prerequisite: `make cross`
# costs 18m06s from a cold build cache (42s warm) because every GOOS/GOARCH
# recompiles the 692-package dependency closure, and PGO makes that a
# from-scratch compile per target (233s with PGO vs 89s without).
#
# Local development compiles for the host OS only:
make build          # host binary, same CGO_ENABLED=0 / GOAMD64=v1 as release
rtk go test ./...   # unit tests on the host
# Run dev server with live go run (PORT=20130 default)
make dev

# Portability pre-flight — THE local step for a go.mod / dependency change
# (§4.F condition 1). Compile-free, so it costs seconds instead of the
# 20+ minutes `make cross-check` spends. Catches a dependency that needs
# cgo, or that ships files for only some platforms.
make dep-check

# Changelog. Per PR: write .changes/<pr-number>-<slug>.md, never CHANGELOG.md.
# Preview what the next release will contain (writes nothing):
go run ./cmd/changelog-merge --tag v1.9.11 --dry-run
# Release time only — files the fragments under ## [TAG], clears .changes/:
make changelog-merge TAG=v1.9.11
# The whole release in one command (bump + changelog-merge + commit + tag + push):
./scripts/release.sh 1.9.16-exp.3      # add --dry-run to preview, --yes to skip prompts
make release VER=1.9.16-exp.3          # same thing via make

# Prove a PR does not touch CHANGELOG.md (prints nothing when clean)
{ rtk git diff --name-only HEAD; rtk git diff --name-only main...HEAD; \
  rtk git status --porcelain | cut -c4-; } | rtk grep -qx CHANGELOG.md

# Git operations (always prefix with rtk)
rtk git status
rtk git diff
```

---

## 9. Provider Addition & Bugfix Playbooks (MANDATORY)

§3 (provider isolation), §4 (Go), §5 (tests) and §7 (sync/PR/fragments) still
bind. This section fixes the order of operations and the file map for the two
most common changes, because a provider registered in one table and missing from
another is half-wired and passes every narrow test.

### A. Adding a provider

Classify the lane first. A provider is registered by data; it does not get a new
branch in the router.

| Lane | Required edits beyond the core tables |
| :--- | :--- |
| LLM, OpenAI-wire API key | none: `ForwardOpenAI` is the default |
| LLM with a non-OpenAI wire | `internal/proxy/executor/<id>.go` + `Register` in `init.go` + executor tests |
| OAuth / CLI session | `KnownOAuthConfigs`, `internal/handlers/oauth/`, `internal/proxy/oauth/`, dashboard probe/validate |
| Media (image/TTS/STT/video) | the lane URL in `ProviderConfig` + handler under `internal/handlers/media/` |
| Web search / fetch | `SearchURL`/`SearchMethod` or `FetchURL`/`FetchMethod` + builder wired in **both** `media_forward.go` (combo) and `media_forward_conn.go` (connection) |
| Live catalog (`modelsFetcher`) | parser in `internal/handlers/chat/live_catalog*.go` + a fake-feed test |
| Custom compatible node | no registry entry; `openai-compatible-*` / `anthropic-compatible-*` fetches its own baseUrl feed |

The core tables every provider needs:

| Concern | File / symbol |
| :--- | :--- |
| Display metadata | `internal/providers/provider_registry.go` → `ProviderRegistry` |
| Wire config | `internal/providers/providers.go` → `KnownProviders` |
| Incoming alias | `internal/providers/aliases.go` → `ProviderAliasMap` |
| Published prefix | `internal/providers/registry_aliases.go` → `RegistryAliases` (only when it differs from the id) |
| Static catalog | `internal/providers/registry_models.go` → `ProviderModels` (key by published alias, and by id when different) |
| Capabilities / window | `internal/providers/capabilities.go` → `providerCapabilities` |

`provider_registry.go` and `registry_models.go` are generated from the upstream
registry. Add entries in the shape they already use; never reformat the files.

1. **Both registry halves or neither.** `ProviderRegistry` without
   `KnownProviders` is shown in the dashboard and cannot be dialled; the reverse
   is invisible. Add the incoming alias to `ProviderAliasMap` and the published
   prefix to `RegistryAliases` when they differ.
2. **Capability gate (§3.E).** Verify the *resolved* value with
   `providers.GetCapabilitiesDetailForModel`, not the table row: an earlier
   window-less entry wins over your later one. The provider's own feed is
   authoritative; models.dev and the upstream tables are the fallback. If the id
   carries a vendor namespace or `:suffix` (`hf:openai/...`,
   `meta-llama/...:free`), confirm `catalogBaseID` and `ProviderAliases` resolve
   it — a missing alias silently drops the provider to the floor. Sweep the
   catalog and pin the exact window in `catalog_sweep_test.go` or a focused test.
3. **Every lane resolves the same window.** Free/paid/zen/go/reseller rows pin
   `ContextWindow`/`MaxOutput`; leave `Reasoning`/`ThinkingFormat` to the shared
   resolution so the `thinking_levels.json` fixture stays green.
4. **Executor only when the wire differs.** A standard OpenAI body needs no
   executor file; a custom envelope must not leak into the shared path (§3.C).
5. **Dashboard surfaces are registry-driven.** Add the icon at
   `web/public/providers/<id>.png`; add `web/src/lib/models.ts`
   (`PROVIDER_ID_TO_ALIAS`, `BUILTIN_MODELS_BY_PROVIDER`) when the builtin
   catalog must list it. No `else if (providerId === ...)` branches.
6. **Wiki is a ratchet.** `wiki/providers.md` must mention the provider;
   `go test ./tools/sitegen/...` fails when a visible registry provider is
   unmentioned, and `tools/sitegen/wiki-baseline.json` may only shrink.
7. **No cross-provider aliasing or substring routing** (§3.A–B). A new provider
   keeps its own id, hosts, credentials and catalog.
8. **Tests:** registry discoverability (a dropped provider fails a test instead
   of silently disappearing), capabilities, executor/forwarder, and a
   `web/e2e/` case only when a Svelte component changed (§6.H).

### B. Fixing a bug

1. **Reproduce first.** A failing test, or a command whose output is the bug.
   `Closes #<n>` belongs in the PR title (GitHub auto-closes from the title only
   on squash merge).
2. **Fix the root cause where it lives.** No input special-casing, no swallowed
   error, no retry for a deterministic failure.
3. **Write the regression test first.** Show it fail on the base commit and pass
   after the fix; both results go in the PR body. If the fix changes an existing
   assertion, name the contract that changed and its source of truth — "tests
   updated" is not a justification (§5.C.5).
4. **Run the callers' tests, not only the new package's.** Green feature tests do
   not prove the call site uses the feature; the intent-routing PR passed its own
   tests while the combo path discarded the result.
5. **Errors:** wrap with `%w`, inspect with `errors.Is`/`errors.As`; never
   `strings.Contains(err.Error(), ...)`; no panic (§4.E).
6. **State the residual gap.** A limitation recorded in code and pinned by a test
   is acceptable; a silent gap is not.

### C. Verification before opening the PR

```bash
golangci-lint run --new-from-rev="$(git merge-base origin/main HEAD)" ./...   # includes govet; what CI's lint job runs
go vet ./...                            # quick whole-tree check while iterating (CI does not run it separately)
go test -count=1 ./...                  # narrow packages while iterating, full suite before push
make test-integration                   # routing / auth / rotation / usage changes
go test ./tools/sitegen/...             # provider wiki ratchet
make vet-svelte                         # any web/src change
make build
```

A change to `go.mod` also runs the portability gate (§4.F). A UI change needs the
e2e gate (§6.H) and the weight/first-paint numbers (§6.F–G).

### D. PR shape

- Branch from clean `origin/main`, never `dev`; keep the diff ≤ ~300 lines.
- Title: `type(scope): sentence (Closes #<n>)`; types from the PR template.
- One `.changes/<pr-number>-<slug>.md` fragment; **never** edit `CHANGELOG.md`
  (the `changeset` CI job rejects it).
- The PR body states the user-visible effect, the failing case before and the
  passing case after, and pastes the verification output.

### E. Other change types

- **Refactor:** behavior-preserving, one responsibility per PR, existing tests
  stay green unmodified; migrate every caller and remove the obsolete code
  instead of leaving an alias or shim.
- **UI:** Svelte 5 runes and the design tokens only; a user-visible change needs
  the `web/e2e/` gate and before/after screenshots (§6.H), plus the bundle and
  first-paint numbers (§6.F–G).
- **DB:** the schema or query change lands on SQLite and PostgreSQL in the same
  PR, with parity and differential tests plus the PG smoke job (§4.H).
- **Dependency:** `go mod tidy` leaves `go.mod` unchanged, the module is a direct
  require, and `make dep-check` is green — the compile-free portability
  pre-flight that resolves every package of the module against every
  `CROSS_TARGETS` pair with cgo off (§4.F, §4.I). The compile-everything
  version (`make cross-check`) is CI's `portability` job, not a local step.

### F. Pitfalls seen in review

- A capability row that exists but loses to an earlier window-less entry; always
  assert the resolved value.
- Provider id ≠ published prefix (`opencode` vs `oc`): display and storage
  aliases stay separate, and a copied model id must resolve through the gateway.
- A media/search provider wired in the connection lane but not the combo lane,
  or the reverse (`media_forward.go` vs `media_forward_conn.go`).
- Green feature tests while the call site is broken; run the callers' tests.
- Editing an existing assertion to match the new behavior without naming the
  contract; that is a recording, not verification.
- A PR cut from `dev` drags unrelated commits; a file absent from `main` blocks
  the PR instead of widening the base.
- A registry entry added without its wiki mention fails `tools/sitegen`; the
  baseline may only shrink.

---

## 10. Sanitation Law (`/pstack:poteto-mode` + `/pstack:no-comments`)

Every pull request in this repository must be **sanitary**: a minimal, clear diff with no needless comments, no speculative code, and no unrequested abstractions. The law combines `/pstack:poteto-mode` (laziness protocol: smallest change, subtract before add, no unrequested abstractions) and `/pstack:no-comments` (Comment Sicko: kill needless comments, keep only what the code cannot express).

### 10.1 The law

1. **Does it need to exist?** Skip speculative features, options, and flexibility nobody asked for. Name the skipped thing in one line if you skip it.
2. **Reuse what is already here.** A helper, type, or pattern already in the codebase wins over new code. Use it the way the surrounding code does.
3. **Stdlib first.** Standard library or a platform feature before a dependency; one line when a reader gets it at a glance; otherwise the minimum code that works.
4. **No unrequested abstractions.** No interface with one implementation, no factory for one product, no config for a value that never changes.
5. **Subtract before you add.** Delete dead weight first; deletion beats addition.
6. **Comments state only `why` the code cannot show.** One line. Kill needless comments, commented-out corpses, narration banners, and workaround sermons. A deliberate simplification keeps a ponytail comment naming the ceiling and upgrade path: `// ponytail: <ceiling>, <upgrade path>`.
7. **Every non-trivial logic leaves ONE runnable check** — an assert-based self-check or one small test file. Trivial changes need none.
8. **Root cause, not symptom.** Fix where the bug lives; no input special-casing, no swallowed error, no retry for a deterministic failure.

### 10.2 Machine-checkable half

The enforceable subset of the law runs on every PR. Run it locally before opening, and CI runs it on the PR branch:

```sh
scripts/sanitation-check.sh              # diffs against origin/main
scripts/sanitation-check.sh <base>       # diffs against an explicit base
```

It checks:

- **No `CHANGELOG.md` hunk in a PR diff** (§7.6). Per-PR entries live in `.changes/<pr-number>-<slug>.md`, never in `CHANGELOG.md`.
- **Diff size stays small** — one responsibility per PR, additions + deletions of more than 300 lines fail the check (CI included). A reviewed PR that legitimately needs more (test-heavy, single concern) sets `SANITATION_MAX_LINES=<n>`.
- **No commented-out code corpses added** in the diff (§10.1.6) — a subset: the check flags block-comment opener forms (`/* if …`) only, not every corpse.

Comments survive only as `why` the code cannot show, a doc comment on a public API, or a `// ponytail:` ceiling note. Run Comment Sicko (`/pstack:no-comments`) on the diff before review; anything it flags that is not a proven keep-list exception is removed.

A PR body states the user-visible effect, the failing case before and the passing case after, and pastes the verification output.
