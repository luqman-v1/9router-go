package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"math"
	"strings"
	"time"

	"9router/proxy/internal/analyticsrange"
	"9router/proxy/internal/pricing"
)

// InsertCompressionAnalytics inserts a telemetry record of a compression run.
func (r *Repo) InsertCompressionAnalytics(ctx context.Context, rec CompressionAnalyticsRecord) error {
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if rec.Mode == "" {
		rec.Mode = "rtk"
	}

	if rec.EstimatedUsdSaved <= 0 && rec.TokensSaved > 0 {
		mp, _ := pricing.GetPricingForModel(rec.Provider, rec.Model)
		rate := mp.InputPer1M
		if rate <= 0 {
			rate = defaultAvgInputPricePerMillion
		}
		rec.EstimatedUsdSaved = math.Round((float64(rec.TokensSaved)/1_000_000.0)*rate*100) / 100
	}

	query := `
	INSERT INTO compressionAnalytics (
	timestamp, provider, model, mode, originalTokens, compressedTokens, tokensSaved,
	durationMs, requestId, actualPromptTokens, actualCompletionTokens,
	actualTotalTokens, actualCacheReadTokens, actualCacheWriteTokens, estimatedUsdSaved, skipReason, rtkCategoryCounts
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err := r.db.ExecContext(ctx, query,
		rec.Timestamp,
		rec.Provider,
		rec.Model,
		rec.Mode,
		rec.OriginalTokens,
		rec.CompressedTokens,
		rec.TokensSaved,
		rec.DurationMs,
		rec.RequestID,
		rec.ActualPromptTokens,
		rec.ActualCompletionTokens,
		rec.ActualTotalTokens,
		rec.ActualCacheReadTokens,
		rec.ActualCacheWriteTokens,
		rec.EstimatedUsdSaved,
		rec.SkipReason,
		rec.RTKCategoryCounts,
	)
	if err != nil {
		return fmt.Errorf("Repo.InsertCompressionAnalytics: %w", err)
	}
	return nil
}

// GetCompressionAnalyticsSummary returns aggregated metrics from
// compressionAnalytics (or a usageHistory backfill) over the given window.
//
// win rather than a since string: the window is decided once, in
// analyticsrange, so the two analytics sections and the Usage Overview cannot
// disagree about what "7d" means. Every statement below reads the same window,
// so the trend chart and the cards above it always describe one period.
func (r *Repo) GetCompressionAnalyticsSummary(ctx context.Context, win analyticsrange.Window) (*CompressionAnalyticsSummary, error) {
	summary := &CompressionAnalyticsSummary{
		ByMode:       make(map[string]CompressionModeStats),
		ByProvider:   make(map[string]CompressionProviderStats),
		ByModel:      make(map[string]CompressionModelStats),
		Trend:        make([]CompressionHourBucket, 0),
		BySkipReason: make(map[string]int64),
		RealUsage: CompressionRealUsage{
			BySource: make(map[string]int64),
		},
		TopSavers: make([]CompressionTopSaver, 0),
	}

	// Which source to aggregate from is decided by whether the window holds any
	// telemetry at all, not by whether the table holds any: an instance whose
	// only runs are older than the selected window reads as empty rather than
	// falling back to a second source and reporting numbers for a different
	// period. That fallback is what made a narrow window show all-time totals.
	var caCount int64
	countQuery := `SELECT COUNT(*) FROM compressionAnalytics` + windowPredicate(win)
	if err := r.db.QueryRowContext(ctx, countQuery, windowArgs(win)...).Scan(&caCount); err != nil {
		return nil, fmt.Errorf("Repo.GetCompressionAnalyticsSummary count: %w", err)
	}

	if caCount > 0 {
		return r.queryCompressionAnalyticsTable(ctx, summary, win)
	}

	return r.queryUsageHistoryBackfill(ctx, summary, win)
}

// windowPredicate renders a window's lower bound as a WHERE fragment, or the
// empty string for the unbounded window.
func windowPredicate(win analyticsrange.Window) string {
	if win.Unbounded() {
		return ""
	}
	return " WHERE timestamp >= ?"
}

// windowArgs returns the bound arguments for a windowPredicate fragment. It
// returns nil for the unbounded window, which pairs with an empty predicate —
// passing an argument to a query that has no placeholder is an error, and
// omitting one that has a placeholder reads every row instead of none.
func windowArgs(win analyticsrange.Window) []any {
	if win.Unbounded() {
		return nil
	}
	return []any{win.Cutoff().Format(time.RFC3339)}
}

// countGroups counts the distinct groups a breakdown query would produce, so
// the response can say what a LIMIT left out.
//
// It re-runs the breakdown without the LIMIT and wraps it in an outer
// COUNT(*). Wrapping rather than folding the breakdown's own columns is
// deliberate: its first column is the group's aggregate, so summing what comes
// back would answer a different question.
//
// Call this only once a breakdown has actually come back full. An uncapped
// count is a second grouped pass over the same rows for a number that is only
// ever read when something was dropped, and measured against a 300k-run ledger
// it duplicated the whole cost of the breakdown it was counting.
func countGroups(ctx context.Context, database *sql.DB, query string, args ...any) int {
	uncapped := query
	if i := strings.LastIndex(uncapped, "\nLIMIT "); i >= 0 {
		uncapped = uncapped[:i]
	}
	var n int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+uncapped+`)`, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}

// droppedGroups reports how many groups a capped breakdown left out, paying for
// the count only when the cap was actually reached: a breakdown that came back
// short dropped nothing, and a count on that path is a second pass over the
// window for an answer already known to be zero.
func droppedGroups(ctx context.Context, database *sql.DB, query string, args []any, kept int) int {
	if kept < maxBreakdownGroups {
		return 0
	}
	return dropCount(countGroups(ctx, database, query, args...), kept)
}

func (r *Repo) queryCompressionAnalyticsTable(ctx context.Context, summary *CompressionAnalyticsSummary, win analyticsrange.Window) (*CompressionAnalyticsSummary, error) {
	whereClause := windowPredicate(win)
	args := windowArgs(win)

	// Scalars
	scalarQuery := fmt.Sprintf(`
SELECT
	COUNT(*) as total,
	COALESCE(SUM(tokensSaved), 0) as totalSaved,
	COALESCE(AVG(CASE WHEN originalTokens > 0 THEN (tokensSaved * 100.0) / originalTokens ELSE 0 END), 0) as avgPct,
	COALESCE(AVG(durationMs), 0) as avgDur,
	COALESCE(SUM(CASE WHEN skipReason IS NOT NULL AND skipReason != '' THEN 1 ELSE 0 END), 0) as skipped
FROM compressionAnalytics %s`, whereClause)

	var (
		total      sql.NullInt64
		totalSaved sql.NullInt64
		avgPct     sql.NullFloat64
		avgDur     sql.NullFloat64
		skipped    sql.NullInt64
	)
	if err := r.db.QueryRowContext(ctx, scalarQuery, args...).Scan(&total, &totalSaved, &avgPct, &avgDur, &skipped); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable scalars: %w", err)
	}

	summary.TotalRequests = total.Int64
	summary.TotalTokensSaved = totalSaved.Int64
	summary.AvgSavingsPct = math.Round(avgPct.Float64)
	summary.AvgDurationMs = int64(math.Round(avgDur.Float64))
	summary.TotalSkipped = skipped.Int64

	// By RTK filter. The per-filter counters ride each row as JSON text, so the
	// same scan feeds both engines and a row that carried none is skipped in
	// SQL rather than parsed.
	if err := r.queryRTKCategoryCounts(ctx, summary, whereClause, args); err != nil {
		return nil, err
	}

	// By Mode
	modeQuery := fmt.Sprintf(`
SELECT
	mode,
	COUNT(*) as cnt,
	COALESCE(SUM(tokensSaved), 0) as saved,
	COALESCE(AVG(CASE WHEN originalTokens > 0 THEN (tokensSaved * 100.0) / originalTokens ELSE 0 END), 0) as avgPct,
	COALESCE(SUM(CASE WHEN skipReason IS NOT NULL AND skipReason != '' THEN 1 ELSE 0 END), 0) as skp
FROM compressionAnalytics %s
GROUP BY mode`, whereClause)

	modeRows, err := r.db.QueryContext(ctx, modeQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by mode: %w", err)
	}
	defer func() { _ = modeRows.Close() }()
	for modeRows.Next() {
		var m string
		var cnt, saved, skp sql.NullInt64
		var pct sql.NullFloat64
		if err := modeRows.Scan(&m, &cnt, &saved, &pct, &skp); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable by mode scan: %w", err)
		}
		summary.ByMode[m] = CompressionModeStats{
			Count:         cnt.Int64,
			TokensSaved:   saved.Int64,
			AvgSavingsPct: math.Round(pct.Float64),
			Skipped:       skp.Int64,
		}
	}
	if err := modeRows.Err(); err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by mode rows: %w", err)
	}

	// By Provider. The blank-provider filter is kept because a run with no
	// provider is not a provider to report, but it is now composed with the
	// window instead of replacing it — the two used to be written as separate
	// branches, which is where a breakdown can end up unbounded while its
	// neighbouring totals are not.
	provWhere := "WHERE provider IS NOT NULL AND provider != ''"
	if !win.Unbounded() {
		provWhere += " AND timestamp >= ?"
	}
	provQuery := fmt.Sprintf(`
SELECT
	COALESCE(provider, 'unknown') as prov,
	COUNT(*) as cnt,
	COALESCE(SUM(tokensSaved), 0) as saved
FROM compressionAnalytics
%s
GROUP BY prov
ORDER BY saved DESC
LIMIT %d`, provWhere, maxBreakdownGroups)

	provRows, err := r.db.QueryContext(ctx, provQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by provider: %w", err)
	}
	defer func() { _ = provRows.Close() }()
	for provRows.Next() {
		var p string
		var cnt, saved sql.NullInt64
		if err := provRows.Scan(&p, &cnt, &saved); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable by provider scan: %w", err)
		}
		summary.ByProvider[p] = CompressionProviderStats{
			Count:       cnt.Int64,
			TokensSaved: saved.Int64,
		}
	}
	if err := provRows.Err(); err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by provider rows: %w", err)
	}
	summary.TruncatedProviders = droppedGroups(ctx, r.db, provQuery, args, len(summary.ByProvider))

	// By Model, bounded and ranked for the same reason.
	modelWhere := "WHERE model IS NOT NULL AND model != ''"
	if !win.Unbounded() {
		modelWhere += " AND timestamp >= ?"
	}
	modelQuery := fmt.Sprintf(`
SELECT
	COALESCE(model, 'unknown') as mdl,
	COUNT(*) as cnt,
	COALESCE(SUM(tokensSaved), 0) as saved,
	COALESCE(AVG(CASE WHEN originalTokens > 0 THEN (tokensSaved * 100.0) / originalTokens ELSE 0 END), 0) as avgPct
FROM compressionAnalytics
%s
GROUP BY mdl
ORDER BY saved DESC
LIMIT %d`, modelWhere, maxBreakdownGroups)

	modelRows, err := r.db.QueryContext(ctx, modelQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by model: %w", err)
	}
	defer func() { _ = modelRows.Close() }()
	for modelRows.Next() {
		var m string
		var cnt, saved sql.NullInt64
		var avgPct sql.NullFloat64
		if err := modelRows.Scan(&m, &cnt, &saved, &avgPct); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable by model scan: %w", err)
		}
		summary.ByModel[m] = CompressionModelStats{
			Count:         cnt.Int64,
			TokensSaved:   saved.Int64,
			AvgSavingsPct: math.Round(avgPct.Float64),
		}
	}
	if err := modelRows.Err(); err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable by model rows: %w", err)
	}
	summary.TruncatedModels = droppedGroups(ctx, r.db, modelQuery, args, len(summary.ByModel))

	// Hourly trend over the same window as everything else.
	//
	// This used to fall back to 24h when the window was unbounded, so choosing
	// "All time" drew a one-day chart above all-time totals. An unbounded
	// window now returns no trend rather than a differently-scoped one: the
	// series would be one bucket per hour since the ledger began, which no
	// chart here can render, and a chart of some other period beside the cards
	// is worse than none.
	trendQuery := `
SELECT
	SUBSTR(timestamp, 1, 13) || ':00:00Z' as hr,
	COUNT(*) as cnt,
	COALESCE(SUM(tokensSaved), 0) as saved
FROM compressionAnalytics` + windowPredicate(win) + `
GROUP BY hr
ORDER BY hr ASC`

	if !win.Unbounded() {
		trendRows, err := r.db.QueryContext(ctx, trendQuery, args...)
		if err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable trend: %w", err)
		}
		defer func() { _ = trendRows.Close() }()
		for trendRows.Next() {
			var hr string
			var cnt, saved sql.NullInt64
			if err := trendRows.Scan(&hr, &cnt, &saved); err != nil {
				return nil, fmt.Errorf("queryCompressionAnalyticsTable trend scan: %w", err)
			}
			summary.Trend = append(summary.Trend, CompressionHourBucket{
				Hour:        hr,
				Count:       cnt.Int64,
				TokensSaved: saved.Int64,
			})
		}
		if err := trendRows.Err(); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable trend rows: %w", err)
		}
	}

	// Real Usage Receipts, bounded by the window alongside their own filter.
	receiptWhere := "WHERE actualPromptTokens > 0 OR actualTotalTokens > 0"
	if !win.Unbounded() {
		receiptWhere += " AND timestamp >= ?"
	}
	receiptQuery := fmt.Sprintf(`
SELECT
	COUNT(*) as receipts,
	COALESCE(SUM(actualPromptTokens), 0) as prompt,
	COALESCE(SUM(actualCompletionTokens), 0) as completion,
	COALESCE(SUM(actualTotalTokens), 0) as total,
	COALESCE(SUM(actualCacheReadTokens), 0) as cacheRead,
	COALESCE(SUM(actualCacheWriteTokens), 0) as cacheWrite
FROM compressionAnalytics
%s`, receiptWhere)

	var (
		rReceipts, rPrompt, rComp, rTotal, rRead, rWrite sql.NullInt64
	)
	if err := r.db.QueryRowContext(ctx, receiptQuery, args...).Scan(&rReceipts, &rPrompt, &rComp, &rTotal, &rRead, &rWrite); err == nil {
		summary.RealUsage.RequestsWithReceipts = rReceipts.Int64
		summary.RealUsage.PromptTokens = rPrompt.Int64
		summary.RealUsage.CompletionTokens = rComp.Int64
		summary.RealUsage.TotalTokens = rTotal.Int64
		summary.RealUsage.CacheReadTokens = rRead.Int64
		summary.RealUsage.CacheWriteTokens = rWrite.Int64
		var dynamicUsd float64
		pQuery := fmt.Sprintf(`
SELECT
	COALESCE(provider, 'unknown') as p,
	COALESCE(model, 'unknown') as m,
	COALESCE(SUM(tokensSaved), 0) as s
FROM compressionAnalytics
%s
GROUP BY p, m
HAVING s > 0
ORDER BY s DESC
LIMIT %d`, whereClause, maxBreakdownGroups)
		pRows, pErr := r.db.QueryContext(ctx, pQuery, args...)
		if pErr != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable savings by provider/model: %w", pErr)
		}
		defer func() { _ = pRows.Close() }()
		for pRows.Next() {
			var p, m string
			var saved int64
			if err := pRows.Scan(&p, &m, &saved); err != nil {
				return nil, fmt.Errorf("queryCompressionAnalyticsTable savings by provider/model scan: %w", err)
			}
			if saved <= 0 {
				continue
			}
			mp, _ := pricing.GetPricingForModel(p, m)
			rate := mp.InputPer1M
			if rate <= 0 {
				rate = defaultAvgInputPricePerMillion
			}
			dynamicUsd += (float64(saved) / 1_000_000.0) * rate
		}
		if err := pRows.Err(); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable savings by provider/model rows: %w", err)
		}
		if dynamicUsd > 0 {
			summary.RealUsage.EstimatedUsdSaved = math.Round(dynamicUsd*100) / 100
		} else {
			summary.RealUsage.EstimatedUsdSaved = math.Round((float64(summary.TotalTokensSaved)/1_000_000.0)*defaultAvgInputPricePerMillion*100) / 100
		}
	}

	// Net ROI efficiency score (tokens saved per ms of compression duration)
	if totalDur := summary.TotalRequests * summary.AvgDurationMs; totalDur > 0 {
		summary.RoiTokensPerMs = math.Round((float64(summary.TotalTokensSaved)/float64(totalDur))*10) / 10
	}

	// Top 10 Biggest Savers
	topQuery := fmt.Sprintf(`
SELECT
	COALESCE(requestId, '') as reqId,
	COALESCE(timestamp, '') as ts,
	COALESCE(provider, 'unknown') as prov,
	COALESCE(model, 'unknown') as mdl,
	COALESCE(mode, 'rtk') as md,
	originalTokens,
	compressedTokens,
	tokensSaved,
	CASE WHEN originalTokens > 0 THEN (tokensSaved * 100.0) / originalTokens ELSE 0 END as pct,
	durationMs,
	COALESCE(estimatedUsdSaved, 0) as usd
FROM compressionAnalytics
%s
ORDER BY tokensSaved DESC
LIMIT 10`, whereClause)

	topRows, err := r.db.QueryContext(ctx, topQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable top savers: %w", err)
	}
	defer func() { _ = topRows.Close() }()
	for topRows.Next() {
		var saver CompressionTopSaver
		var pct, usd sql.NullFloat64
		if err := topRows.Scan(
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
			&usd,
		); err != nil {
			return nil, fmt.Errorf("queryCompressionAnalyticsTable top savers scan: %w", err)
		}
		saver.SavingsPct = math.Round(pct.Float64)
		saver.EstimatedUsd = math.Round(usd.Float64*100) / 100
		summary.TopSavers = append(summary.TopSavers, saver)
	}
	if err := topRows.Err(); err != nil {
		return nil, fmt.Errorf("queryCompressionAnalyticsTable top savers rows: %w", err)
	}

	return summary, nil
}

// queryRTKCategoryCounts folds the per-filter counters of the window's rows
// into summary.ByRTKCategory. One row's counters were written by the tokensaver
// accumulator, so a corrupt or absent blob is skipped rather than failing the
// whole summary: the totals above are still exact without them.
func (r *Repo) queryRTKCategoryCounts(ctx context.Context, summary *CompressionAnalyticsSummary, whereClause string, args []any) error {
	query := fmt.Sprintf(`SELECT rtkCategoryCounts FROM compressionAnalytics %s`, whereClause)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("queryCompressionAnalyticsTable rtk filters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return fmt.Errorf("queryCompressionAnalyticsTable rtk filters scan: %w", err)
		}
		if raw == "" {
			continue
		}
		var perFilter map[string]CompressionRTKCategoryStats
		if err := json.Unmarshal([]byte(raw), &perFilter); err != nil {
			continue
		}
		if summary.ByRTKCategory == nil {
			summary.ByRTKCategory = make(map[string]CompressionRTKCategoryStats, len(perFilter))
		}
		for filter, entry := range perFilter {
			cur := summary.ByRTKCategory[filter]
			cur.Count += entry.Count
			cur.TokensSaved += entry.TokensSaved
			cur.CompressedOutputs += entry.CompressedOutputs
			summary.ByRTKCategory[filter] = cur
		}
	}
	return rows.Err()
}
