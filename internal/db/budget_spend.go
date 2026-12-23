package db

import (
	"context"
	"fmt"
	"strings"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
)

// Per-period budget spend (F-2).
//
// The lifetime token quota measures from a row-id high-water mark on the key
// row, because a lifetime sum never needs a window. A per-period budget does:
// it is the same ledger read bounded by a timestamp floor instead, which is
// what ResolveWindow produces for daily/weekly/monthly. "total" is the one
// period with no floor, and it reads the whole ledger exactly as the lifetime
// quota does.
//
// The attribution terms are the three the lifetime reader already matches —
// the client key's masked form in clientKey, plus the raw and masked
// spellings in apiKey — so a row written by the upstream Next.js dashboard
// counts here too rather than silently dropping out of the budget.
//
// Cost is converted to integer micros exactly once, here. usageHistory.cost
// is a float in USD; the engine that refuses a request compares integers, so
// no float reaches the decision.

const budgetSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)`

const budgetSpendCarryoverQuery = `SELECT
  (SELECT COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0)
     FROM usageHistory WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?))
  + COALESCE((SELECT costMicros FROM usageLedgerCarryover
               WHERE keyId = (SELECT id FROM apiKeys WHERE key = ? LIMIT 1)), 0),
  (SELECT COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
     FROM usageHistory WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?))
  + COALESCE((SELECT tokens FROM usageLedgerCarryover
               WHERE keyId = (SELECT id FROM apiKeys WHERE key = ? LIMIT 1)), 0)`

const budgetTagSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)
  AND instr(',' || COALESCE(tags, '') || ',', ',' || ? || ',') > 0`

const providerBudgetSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE provider = ?`

const providerBudgetSpendCarryoverQuery = `SELECT
  (SELECT COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0)
     FROM usageHistory WHERE provider = ?)
  + COALESCE((SELECT costMicros FROM providerLedgerCarryover WHERE providerId = ?), 0),
  (SELECT COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
     FROM usageHistory WHERE provider = ?)
  + COALESCE((SELECT tokens FROM providerLedgerCarryover WHERE providerId = ?), 0)`

const budgetModelSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)`

func (r *Repo) SpendForKeySince(ctx context.Context, rawKey, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetSpendQuery
	args := []any{masked, rawKey, masked}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	} else {
		query = budgetSpendCarryoverQuery
		args = []any{masked, rawKey, masked, rawKey, masked, rawKey, masked, rawKey}
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key: %w", err)
	}
	return s, nil
}

func (r *Repo) SpendForProviderSince(ctx context.Context, provider, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || provider == "" {
		return budget.Spend{}, nil
	}
	query := providerBudgetSpendQuery
	args := []any{provider}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	} else {
		query = providerBudgetSpendCarryoverQuery
		args = []any{provider, provider, provider, provider}
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for provider %s: %w", provider, err)
	}
	return s, nil
}

func (r *Repo) SpendForKeyTagSince(ctx context.Context, rawKey, tag, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" || tag == "" {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetTagSpendQuery
	args := []any{masked, rawKey, masked, strings.ToLower(strings.TrimSpace(tag))}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key tag: %w", err)
	}
	return s, nil
}

func (r *Repo) SpendForModelSince(ctx context.Context, rawKey string, models []string, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" || len(models) == 0 {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetModelSpendQuery + ` AND model IN (`
	args := []any{masked, rawKey, masked}
	for i, m := range models {
		if i > 0 {
			query += `, `
		}
		query += `?`
		args = append(args, m)
	}
	query += `)`
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key model: %w", err)
	}
	return s, nil
}
