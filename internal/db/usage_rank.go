package db

import (
	"context"
	"fmt"
)

// UsageRank is one model's measured consumption in the routing window.
type UsageRank struct {
	Tokens int64
	Cost   float64
}

const usageRankQuery = `SELECT COALESCE(provider, ''), COALESCE(model, ''),
	       COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0),
	       COALESCE(SUM(COALESCE(cost, 0.0)), 0.0)
FROM usageHistory
WHERE timestamp >= ?
GROUP BY provider, model`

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
