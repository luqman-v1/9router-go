# RFC: Codex connection plan order

**Status:** proposed — awaiting maintainer scope approval.
**Surface:** routing / connection rotation, dashboard UI (proposal only).
**Issue:** see the linked feature request issue.
**References (not parity ports):** decolua/9router manual connection priority at
`src/app/(dashboard)/dashboard/providers/page.js:128-129` and
`src/app/api/providers/client/route.js:71-72` (both read at the pinned snapshot
`5ae63d228`, which is the v0.5.123 release commit and carries no priority logic
of its own), and OmniRoute `v3.8.54`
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
priority — `(a.priority ?? 999) - (b.priority ?? 999)`, then a stable
connected-first tie-break (`providers/page.js:128-129`; the client route uses
`Number.MAX_SAFE_INTEGER` for the absent case, `route.js:71-72`) — and it is what
`connectionSortOrder` does with `999999`
(`internal/db/connections.go:20`).

Ranking is a stable sort over the candidate slice the rotation already produced.
It does not reorder the stored rows and does not write `priority`.

### Unknown, stale and mismatched plans

- **Unknown** (no claim, no stored value): eligible, ranked after every listed
  tier, in manual order. An unknown plan is not a low tier — it is an unranked
  one.
- **Unlisted but known** (a tier the operator left out of the list): same bucket
  as unknown.
- **Stale**: the stored `chatgptPlanType` goes stale when an account changes tier,
  which is exactly why `syncCodexPlanFromUsage` exists. Both selection paths read
  the shared resolver — token claim first, stored value second — so a stale row
  cannot outrank a live claim on either path.
- **Workspace mismatch**: a token that resolves to a different workspace than the
  row was created for is *unknown* for ordering. The gateway must not borrow
  another seat's entitlement to place a connection; `codexquota.ParseSubscription`
  (`internal/codexquota/subscription.go:65`).

### What is preserved

Explicit pins, eligible session affinity, cooldowns, per-model locks, quota
exhaustion filters, model allowlists and service-kind filters all run exactly
where they run today (`internal/handlers/chat/connections.go:479-540`). Plan order
only changes the order of the slice those filters hand to the strategy, and only
for Codex.

### Both selection paths

- **Direct** Codex requests: the candidate slice in
  `internal/handlers/chat/connections.go:479-540` — the one
  `filterCodexQuotaExhausted` and `applyConnectionStrategy` already reorder — is
  ranked by tier before the rotation strategy runs.
- **Combo-backed** Codex requests: the combo's member order is untouched. Plan
  order applies inside the Codex member's own candidate list, at the same call
  site and through the same shared resolver, so both paths rank identically.
- **Non-Codex providers**: untouched. The ranking is gated on
  `provider == "codex"`, the same guard `filterCodexQuotaExhausted` uses.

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
   no-op; explicit pin wins over tier; non-Codex providers unchanged.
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