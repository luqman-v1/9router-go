### fix(usage): bulk-enable is honest about unknown quota and refetches after toggle

- The turn-on-turned-off-accounts action no longer claims the rows "have quota": eligibility also covers rows whose quota is unknown, and the entry now says so ("quota unknown until refreshed").
- Toggling a connection — one row or a bulk action — refetches that row's quota immediately instead of leaving it empty or stale until the auto-refresh tick.
- Port of 9Router Pro v0.5.109-pro.16 (opt46 Q2) operator behavior; no UI ported.