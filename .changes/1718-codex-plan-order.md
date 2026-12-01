### Added

- **Codex connection plan order (opt-in, default off).** Codex account rotation can now
  rank eligible connections by ChatGPT plan tier before the manual `priority` order, so a
  Pro seat is tried ahead of a Free one without the operator renumbering rows by hand.
  - New typed settings `codexPlanOrderEnabled` (bool, default `false`) and
    `codexPlanOrderTiers` (ordered tier labels), served by the existing settings API and
    stored in the settings row — no schema migration. The tier list is normalized on read
    and on write, so an unknown label can never sit in the row ranking nothing.
  - `internal/codexplan` is the single plan resolver (token `chatgpt_plan_type` claim
    first, stored `providerSpecificData.chatgptPlanType` second). The image lane's
    package-private copy moved there; chat rotation reads the same answer.
  - `rankCodexCandidatesByPlan` orders candidates stably by (tier rank, manual priority).
    Tiers the operator left out, unknown plans, and a token whose workspace id differs
    from the row's stored account id all rank after the listed tiers, in manual order. A
    workspace mismatch is never allowed to borrow another seat's entitlement.
  - While enabled the ranking replaces the rotation-strategy sweep for eligible Codex
    candidates in both direct selection (`GetBestConnectionWithContext`) and the 429
    failover pass. Explicit pins and eligible session affinity still win; stored
    priorities are never rewritten; other providers, combo member order, quota, cooldown
    and allowlist behaviour are untouched (AGENTS.md §3 — the helper is a no-op for any
    provider other than `codex`).
  - Dashboard: a "Codex plan order" toggle plus tier-list editor in Profile Settings, and
    a display-only plan badge on each Codex connection row (absent when the tier is
    unknown — the badge never guesses).
  - Verified with unit tests covering direct selection, failover, the disabled default,
    pin and session-affinity precedence, another provider keeping its manual order, combo
    order, and a settings round-trip through `PUT/GET /api/settings`; plus a live-browser
    e2e test (`web/e2e/codexPlanOrder.test.ts`) proving the tier list survives a reload
    and the badge renders for a known plan only.

Implements #1715, from the RFC in #1638.
