# RFC: Codex connection plan order

**Status:** proposed — awaiting maintainer scope approval.
**Surface:** routing / connection rotation, dashboard UI (proposal only).
**Issue:** see the linked feature request issue.
**References (not parity ports):** decolua/9router manual connection priority at
`src/app/(dashboard)/dashboard/providers/page.js:128-129` (`sortByPriority`:
absent priority sorts as `999`, tie-break is connection health) and
`src/app/api/providers/client/route.js:71-72` (absent priority sorts as
`Number.MAX_SAFE_INTEGER`, tie-break is provider name). Both lines were read at
the pinned snapshot `5ae63d228`, which is the v0.5.123 release commit and
carries no priority logic of its own. Also OmniRoute `v3.8.54`
(`open-sse/services/codexPlanEligibility.ts`,
`open-sse/services/combo/accountPreferences.ts`).

This is an original 9router-go proposal. It is not a port of an upstream feature,
and nothing here claims upstream routing parity. No runtime or UI behaviour
changes until the maintainer approves the scope.

## Problem

An operator with several Codex seats cannot express "prefer the paid seat" once.
The only order the gateway honours is the manual one: `providerConnections.priority`
(`internal/db/connections.go:20`, `connectionSortOrder`), which the dashboard edits
one row at a time with the priority chevrons
(`web/src/components/connections/ProviderDetailView.svelte:1738`, `swapPriority`).
Adding an account, or moving one, means re-clicking the whole list, and the order
is per provider — it says nothing about which tier a seat is on.

The tier is already known. A Codex connection stores `chatgptPlanType` in
`providerSpecificData`, written at OAuth/import time and refreshed from live usage
(`internal/handlers/dashboard/usage_codex_plan_sync.go:33`).

It is not yet known to chat rotation. The only resolver today is
`codexPlanType` (`internal/handlers/media/codex_image.go:161`), which is
package-private and has exactly one caller: image generation
(`internal/handlers/media/codex_image.go:139`). `git grep 'codexPlanType('
origin/main` finds no caller under `internal/handlers/chat/`. So plan order needs
a real cross-package change — move or export that resolver into a shared package
(a plan reader beside `internal/codexquota` is the shape this RFC assumes) and
call it from chat candidate rotation — not a read of a value the request path
already computed. Scope must cover that move.

## Proposal

One opt-in setting: **Codex plan order**. When it is on, an eligible Codex
connection whose resolved tier appears in the operator's tier list is ranked by
that list, ahead of connections whose tier is not listed.

### Tier list

- The list is ordered, most preferred first, and holds known tier labels only:
  `free`, `plus`, `pro`, `team`, `enterprise`, `edu` — the same set
  `validCodexPlans` accepts today (`usage_codex_plan_sync.go:33`).
- `go` is included **only** when the connection's own stored plan data says `go`.
  It is never inferred from a model id, a quota window, or a token count.
- A tier the operator did not list is not a tier the gateway invented: those
  connections keep their manual position behind the listed ones.

### Resolution: tier first, manual order inside a tier

Candidates are ranked by `(tier rank, priority)`. `priority` is the existing DB
column and the existing tie-break, so two Plus seats keep the order the operator
set by hand. That is the rule decolua already applies to manual connection
priority — `(a.priority ?? 999) - (b.priority ?? 999)` in `sortByPriority`
(`providers/page.js:128-129`; the client route uses `Number.MAX_SAFE_INTEGER`
for the absent case, `route.js:71-72`) — and it is what `connectionSortOrder`
does with `999999` (`internal/db/connections.go:20`).

Ranking is a stable sort over the candidate slice, and it never rewrites the
stored rows: `priority` is read, not written.

### Unknown, stale and mismatched plans

- **Unknown** (no claim, no stored value): eligible, ranked after every listed
  tier, in manual order. An unknown plan is not a low tier — it is an unranked
  one.
- **Unlisted but known** (a tier the operator left out of the list): same bucket
  as unknown.
- **Stale**: the stored `chatgptPlanType` goes stale when an account changes tier,
  which is exactly why `syncCodexPlanFromUsage` exists. Both selection paths read
  the same resolver (claim first, stored second), so a stale row cannot outrank a
  connection whose token carries a live claim.
- **Claim freshness is not a guarantee.** The claim is read off the access token
  the row holds (`codexPlanType` → `decodeOpenAIAuthClaims`, no signature check),
  so a token that was minted before a tier change keeps asserting the old tier
  until the token is refreshed or `syncCodexPlanFromUsage` rewrites the stored
  value. Ordering is best-effort on claims; a wrong order is a routing
  preference miss, never an entitlement grant.
- **Workspace mismatch**: a token that resolves to a different workspace than the
  row was created for is *unknown* for ordering. The gateway must not borrow
  another seat's entitlement to place a connection; `codexquota.ParseSubscription`
  (`internal/codexquota/subscription.go:65`).

### What is preserved

Explicit pins, eligible session affinity, cooldowns, per-model locks, quota
exhaustion filters, model allowlists and service-kind filters all run exactly
where they run today (`internal/handlers/chat/connections.go:479-540`). Plan
order only changes the order of the slice those filters hand to the rotation, and
only for Codex.

### Two ordering sites, one helper

Codex candidates are ordered in two places, and they are not the same code:

- **Direct** requests: `internal/handlers/chat/connections.go:479-540`
  (`filterCodexQuotaExhausted`, then `applyConnectionStrategy`, then the pick
  loop).
- **429 failover / fallback**: `internal/handlers/chat/fallback.go:221-250` (the
  same `filterCodexQuotaExhausted`, its own affinity hoist, then
  `applyConnectionStrategy` on `allConns`).

Both call one new helper — `rankCodexCandidatesByPlan(provider, conns,
settings)` — placed at the same point in each list: after
`filterCodexQuotaExhausted`, before the strategy. Behaviour then cannot drift
between the first attempt and the failover pass.

The helper is a no-op unless the setting is on and `provider == "codex"`, the
same guard `filterCodexQuotaExhausted` uses, so no other provider's path changes.

### What opt-in mode replaces

Ranking *before* a strategy does not guarantee tier-first: round-robin
(`selectByRecency`), random and least-busy all reorder across the whole slice,
including across tiers. So when Codex plan order is **on**, it replaces that
reordering for Codex: the strategy sweep is skipped and the ranked slice is the
final candidate order. The operator's opt-in is exactly that trade — tier order
instead of rotation spread — and it is stated here so the setting is not read as
an additive tweak.

Inside a tier the manual order is untouched: `priority` still decides, and the
sort is stable, so equal `(tier, priority)` pairs keep the order the DB read
produced. Pins and session affinity still win: an explicit pin is excluded from
the ranking (it is not a candidate), and an affinity-bound connection is still
hoisted ahead of the ranked list, as both sites do today. Cooldowns, per-model
locks and quota filters are unaffected — they run before the helper and after it.

With the setting **off**, nothing changes: both sites keep
`applyConnectionStrategy` exactly as they are now.

Combo-backed Codex requests keep the combo's member order; the helper runs inside
the Codex member's own candidate list at whichever of the two sites the request
reaches.

### Dashboard

- The Codex connection row shows the resolved plan as a badge, reusing
  `web/src/lib/ui/Badge.svelte` and the existing row layout. No new asset, no new
  component family.
- The tier list and the on/off toggle are new fields on the typed settings struct
  `SettingsData` (`internal/db/settings.go:166`), stored as JSON in the existing
  `settings` table. They reach the dashboard through the existing `GET`/`PUT
  /api/settings` handlers (`internal/handlers/dashboard/settings.go:59,70`): no
  `ALTER TABLE`, no SQL migration, no new endpoint.
- The badge is display-only. It never gates a request and never guesses: no plan,
  no badge.

## Non-goals

- No change to `chatgptPlanType` semantics, no new fetch, no new SQL per account.
- No change to combo model order, quota windows, or the Quota Tracker's own sort.
- No plan inference from quota windows, token counts or model ids.
- No change to live accounts, no screenshots of real accounts.

## Compatibility impact

Not "none". Three surfaces change shape, none of them a migration:

- **Settings shape**: two new keys on `SettingsData` (`internal/db/settings.go:166`)
  plus their JSON names. The row stays a JSON blob in `settings`; an older binary
  reading a newer row ignores the unknown keys, and a newer binary reading an
  older row sees the zero value (order off), which is today's behaviour.
- **API payload**: `GET /api/settings` returns the two keys and `PUT/PATCH
  /api/settings` accepts them, through the handlers that already exist
  (`internal/handlers/dashboard/settings.go:59,70`). No new endpoint, no version
  bump.
- **Dashboard settings form**: the tier list editor and the toggle are a new
  block in the existing settings view, persisted by the existing store.

Routing behaviour changes only when the operator turns the setting on.

## Acceptance (after scope approval)

1. Fake-upstream routing tests: preferred tier wins; equal tiers keep manual
   order; unknown/unlisted tier ranks last but stays eligible; disabled mode is a
   no-op; explicit pin wins over tier; non-Codex providers unchanged. Each case
   runs through both ordering sites — the direct pick loop and the 429 failover
   pass — so a drift between them fails the suite.
2. Dashboard E2E: tier list persists across reload; badge renders for a known
   plan and is absent for an unknown one.
3. Sanitized before/after screenshots from the E2E run.

## Alternatives considered

- **Reorder `priority` when the operator edits the tier list.** Rejected: it
  destroys the manual order the operator set, and the next account added starts
  from a list that no longer reflects their intent.
- **Infer tier from the quota window.** Rejected: a window says what is left, not
  what the seat is.
- **Always-on ranking.** Rejected: it would silently change routing for every
  existing Codex operator.