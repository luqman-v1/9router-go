package db

import (
	"context"
	"fmt"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// Self-service reads behind GET /v1/me/status and GET /v1/me/sessions.
//
// Both are the caller's own ledger slice: every statement is attributed with
// the same three-way OR the token-quota and budget readers use (the masked
// client key in clientKey, the raw and masked spellings in apiKey), so a row
// the upstream Next.js dashboard wrote counts for its key too.
//
// Nothing here is windowed in SQL beyond a timestamp floor passed as a
// parameter: usageHistory.timestamp is RFC3339 text, so an RFC3339 bound
// compares lexicographically and needs no engine date function (AGENTS.md
// §4.H — datetime('now') is SQLite-only).

// UsageWindowTotals is one key's spend inside a window.
type UsageWindowTotals struct {
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	TotalTokens      int64   `json:"totalTokens"`
	CostUSD          float64 `json:"costUsd"`
}

// selfServiceAttribution is the key-matching predicate every statement here
// shares. The placeholders are filled by selfServiceArgs in the same order.
const selfServiceAttribution = `(clientKey = ? OR apiKey = ? OR apiKey = ?)`

// selfServiceArgs returns the three attribution bindings for a raw key.
func selfServiceArgs(rawKey string) []any {
	masked := handlerutil.MaskAPIKey(rawKey)
	return []any{masked, rawKey, masked}
}

// GetApiKeyUsageWindow sums one key's requests, tokens and cost recorded at or
// after sinceISO. An empty sinceISO reads the key's whole history, which is
// what the lifetime window asks for.
//
// A key with no history is zero spend, not an error: that is a fresh key.
func (r *Repo) GetApiKeyUsageWindow(ctx context.Context, apiKeyID, plaintextKey, sinceISO string) (UsageWindowTotals, error) {
	if r == nil || r.db == nil || plaintextKey == "" {
		return UsageWindowTotals{}, nil
	}
	query := `SELECT
  COUNT(*),
  COALESCE(SUM(COALESCE(promptTokens, 0)), 0),
  COALESCE(SUM(COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(cost, 0.0)), 0.0)
FROM usageHistory WHERE ` + selfServiceAttribution
	args := selfServiceArgs(plaintextKey)
	if sinceISO != "" {
		query += ` AND timestamp >= ?`
		args = append(args, sinceISO)
	}
	var out UsageWindowTotals
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&out.Requests, &out.PromptTokens, &out.CompletionTokens, &out.TotalTokens, &out.CostUSD,
	); err != nil {
		return UsageWindowTotals{}, fmt.Errorf("api key %s usage window: %w", apiKeyID, err)
	}
	return out, nil
}

// GetApiKeyUsageWindows sums one key's requests, tokens and cost across four
// windows (dayStart, weekStart, monthStart, and lifetime when an arg is "")
// in a single database read using SUM(CASE WHEN ...) aggregates (AGENTS.md §4.A).
func (r *Repo) GetApiKeyUsageWindows(ctx context.Context, apiKeyID, plaintextKey, dayStart, weekStart, monthStart string) (today, thisWeek, thisMonth, lifetime UsageWindowTotals, err error) {
	if r == nil || r.db == nil || plaintextKey == "" {
		return UsageWindowTotals{}, UsageWindowTotals{}, UsageWindowTotals{}, UsageWindowTotals{}, nil
	}
	// One scan, one attribution predicate: each window is a SUM(CASE WHEN
	// timestamp >= ? ...) over the same rows (AGENTS.md §4.A). Lifetime has no
	// floor, so it is the unconditioned aggregate and comes last.
	// Each window is 5 SUM(CASE WHEN timestamp >= ? ...) aggregates; lifetime
	// is the unconditioned aggregate. One scan, one attribution predicate.
	const windowCols = `COALESCE(SUM(CASE WHEN timestamp >= ? THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN timestamp >= ? THEN COALESCE(promptTokens, 0) ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN timestamp >= ? THEN COALESCE(completionTokens, 0) ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN timestamp >= ? THEN COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0) ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN timestamp >= ? THEN COALESCE(cost, 0.0) ELSE 0 END), 0.0)`
	const lifetimeCols = `COUNT(*), COALESCE(SUM(COALESCE(promptTokens, 0)), 0),
  COALESCE(SUM(COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(cost, 0.0)), 0.0)`
	// Placeholders bind in SELECT order: today, thisWeek, thisMonth, then the
	// attribution predicate.
	query := `SELECT ` + windowCols + `, ` + windowCols + `, ` + windowCols + `, ` + lifetimeCols +
		` FROM usageHistory WHERE ` + selfServiceAttribution
	masked := handlerutil.MaskAPIKey(plaintextKey)
	args := []any{
		dayStart, dayStart, dayStart, dayStart, dayStart,
		weekStart, weekStart, weekStart, weekStart, weekStart,
		monthStart, monthStart, monthStart, monthStart, monthStart,
		masked, plaintextKey, masked,
	}
	scanDest := []any{
		&today.Requests, &today.PromptTokens, &today.CompletionTokens, &today.TotalTokens, &today.CostUSD,
		&thisWeek.Requests, &thisWeek.PromptTokens, &thisWeek.CompletionTokens, &thisWeek.TotalTokens, &thisWeek.CostUSD,
		&thisMonth.Requests, &thisMonth.PromptTokens, &thisMonth.CompletionTokens, &thisMonth.TotalTokens, &thisMonth.CostUSD,
		&lifetime.Requests, &lifetime.PromptTokens, &lifetime.CompletionTokens, &lifetime.TotalTokens, &lifetime.CostUSD,
	}
	err = r.db.QueryRowContext(ctx, query, args...).Scan(scanDest...)
	if err != nil {
		return UsageWindowTotals{}, UsageWindowTotals{}, UsageWindowTotals{}, UsageWindowTotals{}, fmt.Errorf("api key %s usage windows: %w", apiKeyID, err)
	}
	return today, thisWeek, thisMonth, lifetime, nil
}

// SelfServiceSessionQuery is the validated filter of GET /v1/me/sessions.
type SelfServiceSessionQuery struct {
	From   string
	To     string
	Sort   string // lastSeen|firstSeen|requests|tokens|cost
	Order  string // asc|desc
	Limit  int
	Offset int
}

// SelfServiceSessionRow is one (provider, model, endpoint) group of a key's
// history — what the caller did, aggregated.
type SelfServiceSessionRow struct {
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	Endpoint         string  `json:"endpoint"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	TotalTokens      int64   `json:"tokens"`
	CostUSD          float64 `json:"costUsd"`
	FirstSeen        string  `json:"firstSeen"`
	LastSeen         string  `json:"lastSeen"`
}

// selfServiceSessionSort maps the wire sort key onto the aggregate it orders
// by. An unknown key falls back to lastSeen, which is the upstream default.
//
// The values are SQL expressions, not result-column names: ORDER BY resolves a
// bare identifier against the input columns of the grouped select first, so
// `ORDER BY LastSeen` is a lookup for a column of usageHistory, not the
// MAX(timestamp) aggregate.
var selfServiceSessionSort = map[string]string{
	"lastSeen":  "MAX(timestamp)",
	"firstSeen": "MIN(timestamp)",
	"requests":  "COUNT(*)",
	"tokens":    "SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0))",
	"cost":      "SUM(COALESCE(cost, 0.0))",
}

// GetApiKeySessions returns one page of a key's session groups plus the total
// group count before pagination.
//
// Grouping is by (provider, model, endpoint): usageHistory records no session
// id, so the triple is the finest identity the ledger carries.
func (r *Repo) GetApiKeySessions(ctx context.Context, apiKeyID, plaintextKey string, q SelfServiceSessionQuery) ([]SelfServiceSessionRow, int, error) {
	if r == nil || r.db == nil || plaintextKey == "" {
		return []SelfServiceSessionRow{}, 0, nil
	}
	where := `WHERE ` + selfServiceAttribution
	args := selfServiceArgs(plaintextKey)
	if q.From != "" {
		where += ` AND timestamp >= ?`
		args = append(args, q.From)
	}
	if q.To != "" {
		where += ` AND timestamp <= ?`
		args = append(args, q.To)
	}

	var totalGroups int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT 1 FROM usageHistory `+where+
			` GROUP BY COALESCE(provider, ''), COALESCE(model, ''), COALESCE(endpoint, ''))`, args...,
	).Scan(&totalGroups); err != nil {
		return nil, 0, fmt.Errorf("api key %s session count: %w", apiKeyID, err)
	}

	sortExpr, ok := selfServiceSessionSort[q.Sort]
	if !ok {
		sortExpr = "MAX(timestamp)"
	}
	dir := "DESC"
	if strings.EqualFold(q.Order, "asc") {
		dir = "ASC"
	}
	limit, offset := q.Limit, q.Offset
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT COALESCE(provider, ''), COALESCE(model, ''), COALESCE(endpoint, ''),
  COUNT(*),
  COALESCE(SUM(COALESCE(promptTokens, 0)), 0),
  COALESCE(SUM(COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0)), 0),
  COALESCE(SUM(COALESCE(cost, 0.0)), 0.0),
  MIN(timestamp), MAX(timestamp)
FROM usageHistory `+where+
			` GROUP BY COALESCE(provider, ''), COALESCE(model, ''), COALESCE(endpoint, '')
ORDER BY `+sortExpr+` `+dir+`, Provider, Model, Endpoint
LIMIT ? OFFSET ?`,
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("api key %s sessions: %w", apiKeyID, err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]SelfServiceSessionRow, 0, 16)
	for rows.Next() {
		var row SelfServiceSessionRow
		if err := rows.Scan(&row.Provider, &row.Model, &row.Endpoint, &row.Requests,
			&row.PromptTokens, &row.CompletionTokens, &row.TotalTokens, &row.CostUSD,
			&row.FirstSeen, &row.LastSeen); err != nil {
			return nil, 0, fmt.Errorf("scan api key %s session: %w", apiKeyID, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate api key %s sessions: %w", apiKeyID, err)
	}
	return out, totalGroups, nil
}
