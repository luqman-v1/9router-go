# RFC: Codex connection plan order

**Status:** proposed — awaiting maintainer scope approval.
**Surface:** routing / connection rotation, dashboard UI (proposal only).
**Issue:** see the linked feature request issue.
**References (not parity ports):** decolua/9router `5ae63d228` (manual connection
priority), OmniRoute `v3.8.54` (`open-sse/services/codexPlanEligibility.ts`,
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
(`internal/handlers/dashboard/usage_codex_plan_sync.go:33`), and the request path
already resolves a plan per connection (`internal/handlers/media/codex_image.go:161`,
`codexPlanType`: token claim first, stored value second). Nothing reads it for
ordering.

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
set by hand. This mirrors what decolua `5ae63d228` already guarantees — manual
priority is the operator's order, and an absent priority sorts last
(`(a.priority || 999) - (b.priority || 999)`), which is what
`connectionSortOrder` does with `999999`.

Ranking is a stable sort over the candidate slice the rotation already produced.
It does not reorder the stored rows and does not write `priority`.

### Unknown, stale and mismatched plans

- **Unknown** (no claim, no stored value): eligible, ranked after every listed
  tier, in manual order. An unknown plan is not a low tier — it is an unranked
  one.
- **Unlisted but known** (a tier the operator left out of the list): same bucket
  as unknown.
- **Stale**: the stored `chatgptPlanType` goes stale when an account changes tier,
  which is exactly why `syncCodexPlanFromUsage` exists. Ordering reads the same
  resolution the request path reads (claim first, stored second), so a stale row
  cannot outrank a live claim.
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

### Direct and combo requests

- **Direct** Codex requests: the candidate list for `provider == "codex"` is
  ranked before the rotation strategy runs.
- **Combo-backed** Codex requests: the combo's member order is untouched. Plan
  order applies inside the Codex member's own candidate list, the same place
  `filterCodexQuotaExhausted` applies.
- **Non-Codex providers**: untouched. No shared code path changes behaviour for
  another provider.

### Dashboard

- The Codex connection row shows the resolved plan as a badge, reusing
  `web/src/lib/ui/Badge.svelte` and the existing row layout. No new asset, no new
  component family.
- The tier list and the on/off toggle live with the other provider settings,
  persisted through the existing settings store.
- The badge is display-only. It never gates a request and never guesses: no plan,
  no badge.

## Non-goals

- No change to `chatgptPlanType` semantics, no new fetch, no new SQL per account.
- No change to combo model order, quota windows, or the Quota Tracker's own sort.
- No plan inference from quota windows, token counts or model ids.
- No change to live accounts, no screenshots of real accounts.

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