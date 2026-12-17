package db

import (
	"context"
	"fmt"
)

// Per-model consumption ranking for the usage-based combo strategy (#2714).
//
// LiteLLM's usage-based-routing ranks deployments by remaining TPM/RPM
// headroom against per-deployment limits; this repo holds no per-member
// limits, so the ranking reads measured consumption instead — the same
// usageHistory ledger the budget readers sum, folded per (provider, model)
// inside a rolling window. One GROUP BY answered through idx_uh_ts, at
// ordering time, for the combos opted into the strategy.

// UsageRank is one model's measured consumption in the routing window.
type UsageRank struct {
	Tokens int64
	Cost   float64
}

// usageRankQuery folds the ledger per (provider, model) since a timestamp
// floor. The floor rides idx_uh_ts like every other windowed read here, so
// the statement is answered from the index rather than a ledger scan; the
// GROUP BY costs one pass over the window, not the table. Engine-neutral
// SQL: COALESCE/SUM/GROUP BY hold on both engines.
const usageRankQuery = `SELECT COALESCE(provider, ''), COALESCE(model, ''),
	       COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0),
	       COALESCE(SUM(COALESCE(cost, 0.0)), 0.0)
FROM usageHistory
WHERE timestamp >= ?
GROUP BY provider, model`

// UsageByModelSince returns per-model token and cost consumption since the
// RFC3339 cutoff, keyed by `provider\x00model` — a model id can itself carry
// a slash, so a "provider/model" key would be ambiguous. A repo without a
// database reads as no usage: the strategy then keeps the stored order.
func (r *Repo) UsageByModelSince(ctx context.Context, since string) (map[string]UsageRank, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, usageRankQuery, since)
	if err != nil {
		return nil, fmt.Errorf("query usage rank since %s: %w", since, err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]UsageRank)
	for rows.Next() {
		var provider, model string
		var rank UsageRank
		if err := rows.Scan(&provider, &model, &rank.Tokens, &rank.Cost); err != nil {
			return nil, fmt.Errorf("scan usage rank: %w", err)
		}
		out[provider+"\x00"+model] = rank
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage rank: %w", err)
	}
	return out, nil
}
