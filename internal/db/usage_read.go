package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// usageHistoryColumns is the projection every usageHistory reader shares.
const usageHistoryColumns = `SELECT timestamp, COALESCE(provider, ''), COALESCE(model, ''), COALESCE(connectionId, ''),
	       COALESCE(apiKey, ''), COALESCE(endpoint, ''), COALESCE(promptTokens, 0),
	       COALESCE(completionTokens, 0), COALESCE(cost, 0.0), COALESCE(status, 'ok'), COALESCE(tokens, '{}')
		FROM usageHistory`

// The three usageHistory reads are named constants because
// usage_query_plan_test.go runs EXPLAIN QUERY PLAN against them. The plan is the
// contract: ordering by rowid forces a full scan that grows with the table and
// runs on the dashboard's 5-second poll, while `timestamp` is covered by
// idx_uh_ts. Keeping the SQL here means that test pins what these functions
// execute rather than a copy that could drift (#138).
const (
	usageHistorySinceQuery = usageHistoryColumns + `
		WHERE timestamp >= ?
		ORDER BY timestamp DESC
	`
	usageHistoryBetweenQuery = usageHistoryColumns + `
		WHERE timestamp > ? AND timestamp <= ?
		ORDER BY timestamp ASC
	`
	usageHistoryRecentQuery = usageHistoryColumns + `
		ORDER BY timestamp DESC
		LIMIT ?
	`
)

// UsageHistoryRow represents a record from the usageHistory table.
type UsageHistoryRow struct {
	Timestamp        string
	Provider         string
	Model            string
	ConnectionID     string
	APIKey           string
	Endpoint         string
	PromptTokens     int
	CompletionTokens int
	Cost             float64
	Status           string
	Tokens           string
}

// GetUsageDailyRecent returns the most recent daily usage records up to limit.

func (r *Repo) GetUsageDailyRecent(limit int) ([]string, error) {
	rows, err := r.db.QueryContext(context.Background(), `SELECT data FROM usageDaily ORDER BY dateKey DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("query recent usageDaily: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var res []string
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("scan usageDaily recent: %w", err)
		}
		res = append(res, data)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageDaily recent: %w", err)
	}
	return res, nil
}

// UsageDailyRow is one usageDaily row: the local date key plus its aggregate
// payload. The chart endpoint needs the key (the existing
// GetUsageDailyRecent drops it), so this keeps both.
type UsageDailyRow struct {
	DateKey string
	Data    string
}

// GetUsageDailyRange returns the most recent daily usage rows up to limit,
// newest first, each with its dateKey.
func (r *Repo) GetUsageDailyRange(limit int) ([]UsageDailyRow, error) {
	rows, err := r.db.Query(`SELECT dateKey, data FROM usageDaily ORDER BY dateKey DESC LIMIT ?`, limit) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("query usageDaily range: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var res []UsageDailyRow
	for rows.Next() {
		var row UsageDailyRow
		if err := rows.Scan(&row.DateKey, &row.Data); err != nil {
			return nil, fmt.Errorf("scan usageDaily range: %w", err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageDaily range: %w", err)
	}
	return res, nil
}

// UsageChartRow is one usageHistory row as the chart needs it: the bucket
// timestamp, the model the family split is derived from, and the token and
// cost totals. The chart reads no other column — in particular not the tokens
// JSON — so it gets its own projection instead of the wide one the stats
// readers share.
type UsageChartRow struct {
	Timestamp        string
	Model            string
	PromptTokens     int
	CompletionTokens int
	Cost             float64
}

// usageChartSinceQuery is the chart's projection of the ledger. The order is
// the caller's business, so the read carries no ORDER BY: the window is
// scanned through idx_uh_ts, and sorting every row of it afterwards would
// cost a sort of the whole window for nothing.
const usageChartSinceQuery = `SELECT timestamp, COALESCE(model, ''),
	       COALESCE(promptTokens, 0), COALESCE(completionTokens, 0), COALESCE(cost, 0.0)
	FROM usageHistory
	WHERE timestamp >= ?`

// GetUsageHistoryChartSince returns the chart projection of the usage history
// since the cutoff.
func (r *Repo) GetUsageHistoryChartSince(cutoff string) ([]UsageChartRow, error) {
	rows, err := r.db.Query(usageChartSinceQuery, cutoff) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("query usageHistory chart since %s: %w", cutoff, err)
	}
	defer func() { _ = rows.Close() }()
	var res []UsageChartRow
	for rows.Next() {
		var row UsageChartRow
		if err := rows.Scan(&row.Timestamp, &row.Model, &row.PromptTokens,
			&row.CompletionTokens, &row.Cost); err != nil {
			return nil, fmt.Errorf("scan usageHistory chart since %s: %w", cutoff, err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageHistory chart since %s: %w", cutoff, err)
	}
	return res, nil
}

// GetUsageHistorySince returns usage history records since the cutoff timestamp.
func (r *Repo) GetUsageHistorySince(cutoff string) ([]UsageHistoryRow, error) {
	rows, err := r.db.QueryContext(context.Background(), usageHistorySinceQuery, cutoff)
	if err != nil {
		return nil, fmt.Errorf("query usageHistory since %s: %w", cutoff, err)
	}
	defer func() { _ = rows.Close() }()

	var res []UsageHistoryRow
	for rows.Next() {
		var row UsageHistoryRow
		if err := rows.Scan(
			&row.Timestamp, &row.Provider, &row.Model, &row.ConnectionID,
			&row.APIKey, &row.Endpoint, &row.PromptTokens, &row.CompletionTokens,
			&row.Cost, &row.Status, &row.Tokens,
		); err != nil {
			return nil, fmt.Errorf("scan usageHistory since %s: %w", cutoff, err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageHistory since %s: %w", cutoff, err)
	}
	return res, nil
}

// GetUsageHistoryWatermark returns the timestamp of the newest usageHistory row.
// It rides idx_uh_ts as a covering-index seek, so it stays O(log n) no matter
// how large the table grows — that is what makes a cached aggregate safe to
// refresh from a delta instead of re-reading the whole window.
func (r *Repo) GetUsageHistoryWatermark() (string, error) {
	var ts string
	if err := r.db.QueryRowContext(context.Background(), `SELECT COALESCE(MAX(timestamp), '') FROM usageHistory`).Scan(&ts); err != nil {
		return "", fmt.Errorf("read usageHistory watermark: %w", err)
	}
	return ts, nil
}

// GetUsageHistoryBetween returns rows in (since, until] — the delta a cached
// window aggregate has yet to fold in. The bounds are exclusive on the low end
// so a row already folded in at the watermark is never counted twice.
func (r *Repo) GetUsageHistoryBetween(since, until string) ([]UsageHistoryRow, error) {
	rows, err := r.db.QueryContext(context.Background(), usageHistoryBetweenQuery, since, until)
	if err != nil {
		return nil, fmt.Errorf("query usageHistory between %s and %s: %w", since, until, err)
	}
	defer func() { _ = rows.Close() }()

	var res []UsageHistoryRow
	for rows.Next() {
		var row UsageHistoryRow
		if err := rows.Scan(&row.Timestamp, &row.Provider, &row.Model, &row.ConnectionID,
			&row.APIKey, &row.Endpoint, &row.PromptTokens, &row.CompletionTokens,
			&row.Cost, &row.Status, &row.Tokens); err != nil {
			return nil, fmt.Errorf("scan usageHistory between %s and %s: %w", since, until, err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageHistory between %s and %s: %w", since, until, err)
	}
	return res, nil
}

// GetRecentUsageHistory returns the latest N usage history records.
func (r *Repo) GetRecentUsageHistory(limit int) ([]UsageHistoryRow, error) {
	rows, err := r.db.QueryContext(context.Background(), usageHistoryRecentQuery, limit)
	if err != nil {
		return nil, fmt.Errorf("query recent usageHistory: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var res []UsageHistoryRow
	for rows.Next() {
		var row UsageHistoryRow
		if err := rows.Scan(
			&row.Timestamp, &row.Provider, &row.Model, &row.ConnectionID,
			&row.APIKey, &row.Endpoint, &row.PromptTokens, &row.CompletionTokens,
			&row.Cost, &row.Status, &row.Tokens,
		); err != nil {
			return nil, fmt.Errorf("scan recent usageHistory: %w", err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent usageHistory: %w", err)
	}
	return res, nil
}

// UsageByRunRow is one usageHistory call tagged with the queried run id
// (#2712). The token splits come off the row's tokens JSON, the same payload
// the dashboard bills from; RequestID is the ledger row's own id, the
// per-request correlation key this fork's single ledger carries.
type UsageByRunRow struct {
	Timestamp           string
	Provider            string
	Model               string
	TokensInput         int
	TokensOutput        int
	TokensCacheRead     int
	TokensCacheCreation int
	TokensReasoning     int
	AmountUSD           float64
	RequestID           string
}

// usageByRunQuery is the by-run exact-match read. The order is the contract
// (newest first), and id DESC breaks same-second ties by insert order —
// usageHistory.timestamp is second-precision, so a run's burst of calls share
// one timestamp and only the row id knows which came later. The equality seeks
// idx_uh_session_tag.
const usageByRunQuery = `SELECT id, timestamp, COALESCE(provider, ''), COALESCE(model, ''),
       COALESCE(promptTokens, 0), COALESCE(completionTokens, 0), COALESCE(cost, 0.0), COALESCE(tokens, '{}')
	FROM usageHistory
	WHERE sessionTag = ?
	ORDER BY timestamp DESC, id DESC`

// GetUsageByRunTag returns the per-call rows one tagged run spent, newest
// first. An empty run tag returns nothing rather than the untagged rows: an
// absent header is not a run, and no caller may read the untagged traffic as
// one.
func (r *Repo) GetUsageByRunTag(runTag string) ([]UsageByRunRow, error) {
	if runTag == "" {
		return nil, nil
	}
	rows, err := r.db.Query(usageByRunQuery, runTag) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("query usageHistory by run tag: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var res []UsageByRunRow
	for rows.Next() {
		var (
			row      UsageByRunRow
			id       int64
			tokensJS string
		)
		if err := rows.Scan(&id, &row.Timestamp, &row.Provider, &row.Model,
			&row.TokensInput, &row.TokensOutput, &row.AmountUSD, &tokensJS); err != nil {
			return nil, fmt.Errorf("scan usageHistory by run tag: %w", err)
		}
		row.RequestID = strconv.FormatInt(id, 10)
		row.TokensCacheRead = extractCachedTokens(tokensJS)
		row.TokensCacheCreation, row.TokensReasoning = tokenSplitExtras(tokensJS)
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usageHistory by run tag: %w", err)
	}
	return res, nil
}

// tokenSplitExtras reads the cache-creation and reasoning buckets off the
// tokens JSON the chat lane writes. The decoder yields float64 for every
// number here, so the reads are pointer-guarded like extractCachedTokens.
func tokenSplitExtras(raw string) (cacheCreation, reasoning int) {
	if raw == "" {
		return 0, 0
	}
	var tokens struct {
		CacheCreation *float64 `json:"cache_creation_input_tokens"`
		Reasoning     *float64 `json:"reasoning_tokens"`
	}
	if json.Unmarshal([]byte(raw), &tokens) != nil {
		return 0, 0
	}
	if tokens.CacheCreation != nil && *tokens.CacheCreation > 0 {
		cacheCreation = int(*tokens.CacheCreation)
	}
	if tokens.Reasoning != nil && *tokens.Reasoning > 0 {
		reasoning = int(*tokens.Reasoning)
	}
	return cacheCreation, reasoning
}

// extractCachedTokens reads cached prompt tokens from the raw tokens JSON payload,
// matching translator.CachedTokensFromJSON precedence without introducing a package cycle.
func extractCachedTokens(raw string) int {
	if raw == "" {
		return 0
	}
	var usage struct {
		CachedTokens          *float64 `json:"cached_tokens"`
		CacheReadInputTokens  *float64 `json:"cache_read_input_tokens"`
		PromptEvalCachedCount *float64 `json:"prompt_eval_cached_count"`
		PromptTokensDetails   *struct {
			CachedTokens *float64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		InputTokensDetails *struct {
			CachedTokens *float64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	}
	if json.Unmarshal([]byte(raw), &usage) != nil {
		return 0
	}
	var promptCached *float64
	if usage.PromptTokensDetails != nil {
		promptCached = usage.PromptTokensDetails.CachedTokens
	}
	var inputCached *float64
	if usage.InputTokensDetails != nil {
		inputCached = usage.InputTokensDetails.CachedTokens
	}
	for _, candidate := range []*float64{
		usage.CachedTokens,
		usage.CacheReadInputTokens,
		promptCached,
		inputCached,
		usage.PromptEvalCachedCount,
	} {
		if candidate != nil && *candidate >= 0 {
			return int(*candidate)
		}
	}
	return 0
}

func getMapIntVal(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		if n, ok := v.(float64); ok {
			return int(n)
		}
		if n, ok := v.(int); ok {
			return n
		}
	}
	return 0
}

func getMapFloatVal(m map[string]any, key string) float64 {
	if v, ok := m[key]; ok {
		if n, ok := v.(float64); ok {
			return n
		}
		if n, ok := v.(int); ok {
			return float64(n)
		}
	}
	return 0
}

func getNestedMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok {
		if sub, ok := v.(map[string]any); ok {
			return sub
		}
	}
	return make(map[string]any)
}
