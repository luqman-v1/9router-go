package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"

	"9router/proxy/internal/analyticsrange"
	"9router/proxy/internal/pricing"
)

func (r *Repo) queryUsageHistoryBackfill(ctx context.Context, summary *CompressionAnalyticsSummary, win analyticsrange.Window) (*CompressionAnalyticsSummary, error) {
	// The saved-token filter is what distinguishes a compressed row, so it
	// leads; the window is appended to it rather than replacing it, for the same
	// reason the provider breakdown above composes its two conditions.
	whereClause := `WHERE tokens IS NOT NULL AND json_valid(tokens) AND CAST(COALESCE(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER), 0) AS INTEGER) > 0`
	args := windowArgs(win)
	if !win.Unbounded() {
		whereClause += " AND timestamp >= ?"
	}

	scalarQuery := fmt.Sprintf(`
SELECT
	COUNT(*) as total,
	COALESCE(SUM(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER)), 0) as totalSaved,
	COALESCE(AVG(CAST(COALESCE(CAST(json_extract(tokens, '$.saved_percent') AS INTEGER), 0) AS REAL)), 0) as avgPct
FROM usageHistory %s`, whereClause)

	var (
		total      sql.NullInt64
		totalSaved sql.NullInt64
		avgPct     sql.NullFloat64
	)
	if err := r.db.QueryRowContext(ctx, scalarQuery, args...).Scan(&total, &totalSaved, &avgPct); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("queryUsageHistoryBackfill scalars: %w", err)
	}

	summary.TotalRequests = total.Int64
	summary.TotalTokensSaved = totalSaved.Int64
	summary.AvgSavingsPct = math.Round(avgPct.Float64)
	summary.AvgDurationMs = 25 // Default heuristic for local token compression

	if summary.TotalRequests > 0 {
		summary.ByMode["rtk"] = CompressionModeStats{
			Count:         summary.TotalRequests,
			TokensSaved:   summary.TotalTokensSaved,
			AvgSavingsPct: summary.AvgSavingsPct,
		}
	}

	// Providers
	provQuery := fmt.Sprintf(`
SELECT
	COALESCE(provider, 'unknown') as prov,
	COUNT(*) as cnt,
	COALESCE(SUM(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER)), 0) as saved
FROM usageHistory %s
GROUP BY prov
ORDER BY saved DESC
LIMIT %d`, whereClause, maxBreakdownGroups)

	provRows, err := r.db.QueryContext(ctx, provQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryUsageHistoryBackfill by provider: %w", err)
	}
	defer func() { _ = provRows.Close() }()
	for provRows.Next() {
		var p string
		var cnt, saved sql.NullInt64
		if err := provRows.Scan(&p, &cnt, &saved); err != nil {
			return nil, fmt.Errorf("queryUsageHistoryBackfill by provider scan: %w", err)
		}
		summary.ByProvider[p] = CompressionProviderStats{
			Count:       cnt.Int64,
			TokensSaved: saved.Int64,
		}
	}
	if err := provRows.Err(); err != nil {
		return nil, fmt.Errorf("queryUsageHistoryBackfill by provider rows: %w", err)
	}
	summary.TruncatedProviders = droppedGroups(ctx, r.db, provQuery, args, len(summary.ByProvider))

	// Hourly trend, bounded by the same window and skipping the unbounded one
	// for the same reason the table path does.
	trendQuery := fmt.Sprintf(`
SELECT
	SUBSTR(timestamp, 1, 13) || ':00:00Z' as hr,
	COUNT(*) as cnt,
	COALESCE(SUM(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER)), 0) as saved
FROM usageHistory
%s
GROUP BY hr
ORDER BY hr ASC`, whereClause)

	if !win.Unbounded() {
		trendRows, err := r.db.QueryContext(ctx, trendQuery, args...)
		if err != nil {
			return nil, fmt.Errorf("queryUsageHistoryBackfill trend: %w", err)
		}
		defer func() { _ = trendRows.Close() }()
		for trendRows.Next() {
			var hr string
			var cnt, saved sql.NullInt64
			if err := trendRows.Scan(&hr, &cnt, &saved); err != nil {
				return nil, fmt.Errorf("queryUsageHistoryBackfill trend scan: %w", err)
			}
			summary.Trend = append(summary.Trend, CompressionHourBucket{
				Hour:        hr,
				Count:       cnt.Int64,
				TokensSaved: saved.Int64,
			})
		}
		if err := trendRows.Err(); err != nil {
			return nil, fmt.Errorf("queryUsageHistoryBackfill trend rows: %w", err)
		}
	}

	// Real Usage
	summary.RealUsage.RequestsWithReceipts = summary.TotalRequests
	summary.RealUsage.EstimatedUsdSaved = math.Round((float64(summary.TotalTokensSaved)/1_000_000.0)*3.0*100) / 100

	if totalDur := summary.TotalRequests * summary.AvgDurationMs; totalDur > 0 {
		summary.RoiTokensPerMs = math.Round((float64(summary.TotalTokensSaved)/float64(totalDur))*10) / 10
	}

	// Backfill Top Savers from usageHistory
	uhTopQuery := fmt.Sprintf(`
SELECT
	COALESCE(CAST(id AS TEXT), '') as reqId,
	COALESCE(timestamp, '') as ts,
	COALESCE(provider, 'unknown') as prov,
	COALESCE(model, 'unknown') as mdl,
	'rtk' as md,
	CAST(COALESCE(CAST(json_extract(tokens, '$.original_input_tokens') AS INTEGER), promptTokens) AS INTEGER) as origTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.compressed_input_tokens') AS INTEGER), promptTokens) AS INTEGER) as compTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER), 0) AS INTEGER) as savedTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.saved_percent') AS INTEGER), 0) AS REAL) as pct,
	25 as durMs
FROM usageHistory
%s
ORDER BY savedTok DESC
LIMIT 10`, whereClause)

	uhTopRows, err := r.db.QueryContext(ctx, uhTopQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryUsageHistoryBackfill top savers: %w", err)
	}
	defer func() { _ = uhTopRows.Close() }()
	for uhTopRows.Next() {
		var saver CompressionTopSaver
		var pct sql.NullFloat64
		if err := uhTopRows.Scan(
			&saver.RequestID,
			&saver.Timestamp,
			&saver.Provider,
			&saver.Model,
			&saver.Mode,
			&saver.OriginalTokens,
			&saver.CompressedTokens,
			&saver.TokensSaved,
			&pct,
			&saver.DurationMs,
		); err != nil {
			return nil, fmt.Errorf("queryUsageHistoryBackfill top savers scan: %w", err)
		}
		saver.SavingsPct = math.Round(pct.Float64)
		mp, _ := pricing.GetPricingForModel(saver.Provider, saver.Model)
		rate := mp.InputPer1M
		if rate <= 0 {
			rate = defaultAvgInputPricePerMillion
		}
		saver.EstimatedUsd = math.Round((float64(saver.TokensSaved)/1_000_000.0)*rate*100) / 100
		summary.TopSavers = append(summary.TopSavers, saver)
	}
	if err := uhTopRows.Err(); err != nil {
		return nil, fmt.Errorf("queryUsageHistoryBackfill top savers rows: %w", err)
	}

	return summary, nil
}

// BackfillCompressionAnalytics migrates historical compression telemetry from requestDetails
// and usageHistory into compressionAnalytics if not already performed.
func BackfillCompressionAnalytics(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}

	// 1. Check if migration already ran
	var done string
	err := db.QueryRowContext(ctx, `SELECT value FROM _meta WHERE key = 'migration_compression_backfill_done'`).Scan(&done)
	if err == nil && done == "true" {
		return nil
	}

	// 2. Query requestDetails with compression tokens
	rdQuery := `
SELECT
	id,
	timestamp,
	provider,
	COALESCE(model, '') as model,
	data,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.original_input_tokens') AS INTEGER), 0) AS INTEGER) as origTokens,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.compressed_input_tokens') AS INTEGER), 0) AS INTEGER) as compTokens,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.saved_tokens') AS INTEGER), 0) AS INTEGER) as savedTokens,
	CAST(COALESCE(CAST(json_extract(data, '$.latency.total') AS INTEGER), 0) AS INTEGER) as durMs,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.prompt_tokens') AS INTEGER), 0) AS INTEGER) as promptTokens,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.completion_tokens') AS INTEGER), 0) AS INTEGER) as compTokens2,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.cached_tokens') AS INTEGER), 0) AS INTEGER) as cachedTokens,
	CAST(COALESCE(CAST(json_extract(data, '$.tokens.cache_creation_input_tokens') AS INTEGER), 0) AS INTEGER) as cacheWriteTokens
FROM requestDetails
WHERE data IS NOT NULL AND json_valid(data)
  AND CAST(COALESCE(CAST(json_extract(data, '$.tokens.saved_tokens') AS INTEGER), 0) AS INTEGER) > 0`

	rows, err := db.QueryContext(ctx, rdQuery)
	if err != nil {
		return fmt.Errorf("BackfillCompressionAnalytics requestDetails query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	insertStmt, prepErr := db.PrepareContext(ctx, `
INSERT INTO compressionAnalytics (
	timestamp, provider, model, mode, originalTokens, compressedTokens, tokensSaved,
	durationMs, requestId, actualPromptTokens, actualCompletionTokens,
	actualTotalTokens, actualCacheReadTokens, actualCacheWriteTokens, estimatedUsdSaved, skipReason
)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ''
WHERE NOT EXISTS (SELECT 1 FROM compressionAnalytics ca WHERE ca.requestId = ?)`)
	if prepErr != nil {
		return fmt.Errorf("BackfillCompressionAnalytics prepare requestDetails insert: %w", prepErr)
	}
	defer func() { _ = insertStmt.Close() }()
	for rows.Next() {
		var (
			id, ts, prov, mdl, data                    string
			origTok, compTok, savedTok, durMs          int
			promptTok, compTok2, cachedTok, cacheWrTok int
		)
		if err := rows.Scan(
			&id, &ts, &prov, &mdl, &data,
			&origTok, &compTok, &savedTok, &durMs,
			&promptTok, &compTok2, &cachedTok, &cacheWrTok,
		); err != nil {
			return fmt.Errorf("BackfillCompressionAnalytics scan requestDetails row: %w", err)
		}
		mode := classifyHistoricalMode(data, savedTok)
		totalTok := promptTok + compTok2
		mp, _ := pricing.GetPricingForModel(prov, mdl)
		rate := mp.InputPer1M
		if rate <= 0 {
			rate = defaultAvgInputPricePerMillion
		}
		estUsd := math.Round((float64(savedTok)/1_000_000.0)*rate*100) / 100
		if _, err := insertStmt.ExecContext(ctx,
			ts, prov, mdl, mode, origTok, compTok, savedTok,
			durMs, id, promptTok, compTok2,
			totalTok, cachedTok, cacheWrTok, estUsd,
			id,
		); err != nil {
			return fmt.Errorf("BackfillCompressionAnalytics insert requestDetails row: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("BackfillCompressionAnalytics requestDetails rows: %w", err)
	}

	// 3. Fallback: also backfill from usageHistory for rows not covered by requestDetails
	uhQuery := `
SELECT
	COALESCE(timestamp, ''),
	COALESCE(provider, 'unknown'),
	COALESCE(model, 'unknown'),
	CAST(COALESCE(CAST(json_extract(tokens, '$.original_input_tokens') AS INTEGER), promptTokens) AS INTEGER) as origTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.compressed_input_tokens') AS INTEGER), promptTokens) AS INTEGER) as compTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER), 0) AS INTEGER) as savedTok,
	promptTokens,
	completionTokens,
	CAST(COALESCE(CAST(json_extract(tokens, '$.cached_tokens') AS INTEGER), 0) AS INTEGER) as cachedTok,
	CAST(COALESCE(CAST(json_extract(tokens, '$.cache_creation_input_tokens') AS INTEGER), 0) AS INTEGER) as cacheWrTok
FROM usageHistory
WHERE tokens IS NOT NULL AND json_valid(tokens)
  AND CAST(COALESCE(CAST(json_extract(tokens, '$.saved_tokens') AS INTEGER), 0) AS INTEGER) > 0`

	uhRows, err := db.QueryContext(ctx, uhQuery)
	if err != nil {
		return fmt.Errorf("BackfillCompressionAnalytics usageHistory query: %w", err)
	}
	defer func() { _ = uhRows.Close() }()

	uhInsertStmt, prepErr := db.PrepareContext(ctx, `
INSERT INTO compressionAnalytics (
	timestamp, provider, model, mode, originalTokens, compressedTokens, tokensSaved,
	durationMs, requestId, actualPromptTokens, actualCompletionTokens,
	actualTotalTokens, actualCacheReadTokens, actualCacheWriteTokens, estimatedUsdSaved, skipReason
)
SELECT ?, ?, ?, 'stacked', ?, ?, ?, 25, '', ?, ?, ?, ?, ?, ?, ''
WHERE NOT EXISTS (
	SELECT 1 FROM compressionAnalytics ca
	WHERE ca.timestamp = ? AND ca.provider = ? AND ca.tokensSaved = ?
)`)
	if prepErr != nil {
		return fmt.Errorf("BackfillCompressionAnalytics prepare usageHistory insert: %w", prepErr)
	}
	defer func() { _ = uhInsertStmt.Close() }()
	for uhRows.Next() {
		var (
			ts, prov, mdl                              string
			origTok, compTok, savedTok                 int
			promptTok, compTok2, cachedTok, cacheWrTok int
		)
		if err := uhRows.Scan(
			&ts, &prov, &mdl,
			&origTok, &compTok, &savedTok,
			&promptTok, &compTok2, &cachedTok, &cacheWrTok,
		); err != nil {
			return fmt.Errorf("BackfillCompressionAnalytics scan usageHistory row: %w", err)
		}
		totalTok := promptTok + compTok2
		mp, _ := pricing.GetPricingForModel(prov, mdl)
		rate := mp.InputPer1M
		if rate <= 0 {
			rate = defaultAvgInputPricePerMillion
		}
		estUsd := math.Round((float64(savedTok)/1_000_000.0)*rate*100) / 100
		if _, err := uhInsertStmt.ExecContext(ctx,
			ts, prov, mdl, origTok, compTok, savedTok,
			promptTok, compTok2, totalTok, cachedTok, cacheWrTok, estUsd,
			ts, prov, savedTok,
		); err != nil {
			return fmt.Errorf("BackfillCompressionAnalytics insert usageHistory row: %w", err)
		}
	}
	if err := uhRows.Err(); err != nil {
		return fmt.Errorf("BackfillCompressionAnalytics usageHistory rows: %w", err)
	}

	// 4. Mark migration done in _meta
	_, err = db.ExecContext(ctx, `INSERT INTO _meta (key, value) VALUES ('migration_compression_backfill_done', 'true') ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
	if err != nil {
		return fmt.Errorf("BackfillCompressionAnalytics mark done: %w", err)
	}

	return nil
}

func classifyHistoricalMode(data string, savedTokens int) string {
	hasCaveman := strings.Contains(data, "terse caveman") || strings.Contains(data, "Caveman")
	hasADHD := strings.Contains(data, "ADHD") || strings.Contains(data, "action-first")
	hasPonytail := strings.Contains(data, "ponytail") || strings.Contains(data, "Ponytail")

	personaCount := 0
	if hasCaveman {
		personaCount++
	}
	if hasADHD {
		personaCount++
	}
	if hasPonytail {
		personaCount++
	}

	// A persona is present whenever any of the three prompts matched. "stacked"
	// is RTK compression applied *on top of* a persona prompt, so it needs both
	// savings and a persona; a lone persona prompt with no measurable savings is
	// classified by the persona alone.
	if personaCount > 0 {
		if savedTokens > 0 {
			return "stacked"
		}
		switch {
		case hasCaveman:
			return "caveman"
		case hasADHD:
			return "adhd"
		case hasPonytail:
			return "ponytail"
		}
	}
	if savedTokens > 0 {
		return "rtk"
	}
	return "none"
}
