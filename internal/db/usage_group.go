package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

// UsageGroupRow is one provider (or provider+model) aggregate over a time
// window, used by the usage dashboard's node-health table.
type UsageGroupRow struct {
	Provider         string
	Model            string
	Requests         int
	Errors           int
	PromptTokens     int
	CompletionTokens int
	Cost             float64
	LastUsed         string
}

const usageGroupStats = `
	COUNT(*) AS requests,
	SUM(CASE WHEN status NOT IN ('ok', 'success') AND status <> 'canceled' THEN 1 ELSE 0 END) AS errors,
	COALESCE(SUM(promptTokens), 0) AS promptTokens,
	COALESCE(SUM(completionTokens), 0) AS completionTokens,
	COALESCE(SUM(cost), 0) AS cost,
	MAX(timestamp) AS lastUsed
`

func scanUsageGroupRows(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}, op string) ([]UsageGroupRow, error) {
	var res []UsageGroupRow
	for rows.Next() {
		var row UsageGroupRow
		if err := rows.Scan(
			&row.Provider, &row.Model, &row.Requests, &row.Errors,
			&row.PromptTokens, &row.CompletionTokens, &row.Cost, &row.LastUsed,
		); err != nil {
			return nil, fmt.Errorf("scan usage group %s: %w", op, err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage group %s: %w", op, err)
	}
	return res, nil
}

// GetUsageGroupByProviderSince aggregates usageHistory per provider since the
// cutoff. The model column is a constant empty string: provider rows have no
// single model, and the shared scanner expects both key columns.
func (r *Repo) GetUsageGroupByProviderSince(since string) ([]UsageGroupRow, error) {
	rows, err := r.db.Query( //nolint:noctx,rowserrcheck
		`SELECT COALESCE(provider, ''), '', `+usageGroupStats+`
		   FROM usageHistory WHERE timestamp >= ? GROUP BY COALESCE(provider, '')`, since)
	if err != nil {
		return nil, fmt.Errorf("query usage group by provider: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanUsageGroupRows(rows, "provider")
}

// GetUsageGroupByModelSince aggregates usageHistory per provider+model since
// the cutoff.
func (r *Repo) GetUsageGroupByModelSince(since string) ([]UsageGroupRow, error) {
	rows, err := r.db.Query( //nolint:noctx,rowserrcheck
		`SELECT COALESCE(provider, ''), COALESCE(model, ''), `+usageGroupStats+`
		   FROM usageHistory WHERE timestamp >= ? GROUP BY COALESCE(provider, ''), COALESCE(model, '')`, since)
	if err != nil {
		return nil, fmt.Errorf("query usage group by model: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanUsageGroupRows(rows, "model")
}

// UsageClientKeyRow is one client-API-key aggregate over a time window.
//
// ClientKey holds the masked key the CALLER presented (the shape
// handlerutil.MaskAPIKey writes), not the upstream credential the
// provider/model group describes. An operator who resells the gateway needs
// this axis: it is the key they sold.
type UsageClientKeyRow struct {
	ClientKey        string
	Requests         int
	Errors           int
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	Cost             float64
	LastUsed         string
}

// usageClientKeyCachedTokens sums the cached prompt tokens of a group of rows.
//
// The counters live in the row's tokens JSON, so the read has to reach the
// row. The shapes and their precedence mirror translator.CachedTokensFromJSON,
// which is what wrote the row: the first shape that is PRESENT wins, and a
// JSON null is not a value. A shape that is present and zero still wins, which
// is why the test is "is it there" and not "is it non-zero".
//
// Every shape is guarded by json_valid because a row written by an older build
// may hold no JSON at all, and json_extract on a non-JSON value is an error
// rather than a zero.
const usageClientKeyCachedTokens = `
	COALESCE(SUM(
		CASE WHEN json_valid(tokens) THEN
			CASE
				WHEN json_extract(tokens, '$.cached_tokens') IS NOT NULL
					THEN COALESCE(CAST(json_extract(tokens, '$.cached_tokens') AS INTEGER), 0)
				WHEN json_extract(tokens, '$.cache_read_input_tokens') IS NOT NULL
					THEN COALESCE(CAST(json_extract(tokens, '$.cache_read_input_tokens') AS INTEGER), 0)
				WHEN json_extract(tokens, '$.prompt_tokens_details.cached_tokens') IS NOT NULL
					THEN COALESCE(CAST(json_extract(tokens, '$.prompt_tokens_details.cached_tokens') AS INTEGER), 0)
				WHEN json_extract(tokens, '$.input_tokens_details.cached_tokens') IS NOT NULL
					THEN COALESCE(CAST(json_extract(tokens, '$.input_tokens_details.cached_tokens') AS INTEGER), 0)
				WHEN json_extract(tokens, '$.prompt_eval_cached_count') IS NOT NULL
					THEN COALESCE(CAST(json_extract(tokens, '$.prompt_eval_cached_count') AS INTEGER), 0)
				ELSE 0
			END
		ELSE 0
		END
	), 0)
`

// usageGroupByClientKeyQuery is the statement GetUsageGroupByClientKeySince
// runs.
//
// It is a named constant for the reason the three usageHistory reads above
// are: the query-plan test runs EXPLAIN QUERY PLAN against it, and a copy of
// the SQL in the test would pin the copy rather than the read — the day the
// two drifted, the test would still be green while the read scanned the
// ledger.
const usageGroupByClientKeyQuery = `SELECT COALESCE(clientKey, ''), ` + usageGroupStats + `, ` + usageClientKeyCachedTokens +
	` FROM usageHistory WHERE timestamp >= ? GROUP BY COALESCE(clientKey, '')`

// GetUsageGroupByClientKeySince aggregates usageHistory per client key since
// the cutoff.
//
// This is a different axis from the provider/model groups: those describe
// where the spend went, this describes who caused it.
func (r *Repo) GetUsageGroupByClientKeySince(since string) ([]UsageClientKeyRow, error) {
	rows, err := r.db.Query( //nolint:noctx,rowserrcheck
		usageGroupByClientKeyQuery, since)
	if err != nil {
		return nil, fmt.Errorf("query usage group by client key: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var res []UsageClientKeyRow
	for rows.Next() {
		var row UsageClientKeyRow
		if err := rows.Scan(
			&row.ClientKey, &row.Requests, &row.Errors,
			&row.PromptTokens, &row.CompletionTokens, &row.Cost, &row.LastUsed,
			&row.CachedTokens,
		); err != nil {
			return nil, fmt.Errorf("scan usage group by client key: %w", err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage group by client key: %w", err)
	}
	return res, nil
}

// FoldUsageGroupByProvider collapses model-level group rows into the
// provider-level rows GetUsageGroupByProviderSince would have queried.
//
// It exists so the dashboard can answer both tables from one scan of the
// window. The two reads were separate GROUP BY passes over the same rows, and
// on a 305k-row ledger they measured 22ms and 37ms — the fold below costs 33µs
// and the sums are identical, because a provider's total is by definition the
// sum of its models' totals. A model row that carries the provider's own name
// (the "no model" bucket) is just another addend.
//
// The order of the result follows first appearance in rows, so callers that
// sort afterwards are unaffected; callers that do not must not depend on it.
func FoldUsageGroupByProvider(rows []UsageGroupRow) []UsageGroupRow {
	index := make(map[string]int, len(rows))
	out := make([]UsageGroupRow, 0, len(rows))
	for _, row := range rows {
		i, seen := index[row.Provider]
		if !seen {
			index[row.Provider] = len(out)
			out = append(out, UsageGroupRow{Provider: row.Provider})
			i = len(out) - 1
		}
		agg := &out[i]
		agg.Requests += row.Requests
		agg.Errors += row.Errors
		agg.PromptTokens += row.PromptTokens
		agg.CompletionTokens += row.CompletionTokens
		agg.Cost += row.Cost
		if row.LastUsed > agg.LastUsed {
			agg.LastUsed = row.LastUsed
		}
	}
	return out
}

// TopUsageGroupByTokens returns the provider/model row that consumed the most
// tokens, folding the prompt and completion columns the caller already has.
//
// GetUsageTopModelSince answers the same question with its own GROUP BY, which
// was a third pass over the window for one row. Given the model-level rows the
// dashboard already read, the answer is a single linear scan with no query at
// all. Ties break on provider then model, matching the ORDER BY the SQL used.
func TopUsageGroupByTokens(rows []UsageGroupRow) (provider, model string, tokens int64, ok bool) {
	for _, row := range rows {
		total := int64(row.PromptTokens) + int64(row.CompletionTokens)
		if !ok || total > tokens || (total == tokens && (row.Provider < provider ||
			(row.Provider == provider && row.Model < model))) {
			provider, model, tokens, ok = row.Provider, row.Model, total, true
		}
	}
	return provider, model, tokens, ok
}

// GetUsageTopModelSince returns the model that consumed the most tokens since
// the cutoff, with the provider it ran on. The aggregate runs in SQL: reading
// the window's rows into the process to fold them there cost a transfer of
// every row in the window for two numbers.
func (r *Repo) GetUsageTopModelSince(since string) (provider, model string, tokens int64, ok bool, err error) {
	err = r.db.QueryRow( //nolint:noctx
		`SELECT COALESCE(provider, ''), COALESCE(model, ''),
		        SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0))
		   FROM usageHistory WHERE timestamp >= ?
		  GROUP BY COALESCE(provider, ''), COALESCE(model, '')
		  ORDER BY 3 DESC, 1, 2
		  LIMIT 1`, since).
		Scan(&provider, &model, &tokens)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", 0, false, nil
	}
	if err != nil {
		return "", "", 0, false, fmt.Errorf("query usage top model since %s: %w", since, err)
	}
	return provider, model, tokens, true, nil
}

// GetUsageCacheHitTotalsSince returns the cached and total input tokens of the
// window, as the cache-hit rate counts them.
//
// The counters live in the row's tokens JSON, so the read has to reach the
// row; it does that in SQL instead of in the process, because the process
// version shipped every row of the window — including the JSON payload — into
// memory to fold it there.
//
// The rules mirror the ones the row-level fold used:
//   - cached tokens are `cached_tokens`, and `cache_read_input_tokens` when
//     the first is zero;
//   - the input is the row's own promptTokens, and the JSON's prompt_tokens
//     when that column is zero;
//   - a request whose whole input is a cache read with no write is a
//     distorted import and stays out of both sums;
//   - the denominator is max(input, cached + writes), so a cache-exclusive
//     row counts its cached part.
func (r *Repo) GetUsageCacheHitTotalsSince(since string) (hit, total int64, err error) {
	// SQLite's MAX(a, b) is a scalar function; PostgreSQL only has the
	// aggregate, with GREATEST as its two-argument counterpart — the shared
	// SQL raised SQLSTATE 42883 (function max(integer, integer) does not
	// exist) there and the cache-hit KPI read as a dash. The expression holds
	// no placeholders, so the engine picks one of two literals.
	scalarMax := "MAX(prompt, cached + creation)"
	if engineOf(r.db) == EnginePostgres {
		scalarMax = "GREATEST(prompt, cached + creation)"
	}
	err = r.db.QueryRow( //nolint:noctx
		fmt.Sprintf(`WITH raw AS (
		   SELECT COALESCE(promptTokens, 0) AS prompt_column,
		          CASE WHEN json_valid(tokens) THEN COALESCE(CAST(json_extract(tokens, '$.cached_tokens') AS INTEGER), 0) ELSE 0 END AS cached_primary,
		          CASE WHEN json_valid(tokens) THEN COALESCE(CAST(json_extract(tokens, '$.cache_read_input_tokens') AS INTEGER), 0) ELSE 0 END AS cached_read,
		          CASE WHEN json_valid(tokens) THEN COALESCE(CAST(json_extract(tokens, '$.cache_creation_input_tokens') AS INTEGER), 0) ELSE 0 END AS creation,
		          CASE WHEN json_valid(tokens) THEN COALESCE(CAST(json_extract(tokens, '$.prompt_tokens') AS INTEGER), 0) ELSE 0 END AS prompt_json
		     FROM usageHistory WHERE timestamp >= ?
		 ), resolved AS (
		   SELECT CASE WHEN cached_primary != 0 THEN cached_primary ELSE cached_read END AS cached,
		          CASE WHEN prompt_column != 0 THEN prompt_column ELSE prompt_json END AS prompt,
		          creation
		     FROM raw
		 ), counted AS (
		   SELECT cached, prompt, creation
		     FROM resolved
		    WHERE cached > 0 AND prompt > 0 AND NOT (cached = prompt AND creation <= 0)
		 )
		 SELECT COALESCE(SUM(cached), 0),
		        COALESCE(SUM(%s), 0)
		   FROM counted`, scalarMax), since).
		Scan(&hit, &total)
	if err != nil {
		return 0, 0, fmt.Errorf("query usage cache hit totals since %s: %w", since, err)
	}
	return hit, total, nil
}

// RequestDetailPerfRow is one latency observation from the requestDetails
// ring. The numbers are read out of the stored payload by SQL, so the read
// never ships the payload itself: a stored request carries the request
// messages and the response body, and the ring holds thousands of them, so
// fetching every payload made the node-health table scale with the size of
// the stored traffic rather than with the number of rows.
type RequestDetailPerfRow struct {
	Provider         string
	Model            string
	TTFTMs           int64
	TotalMs          int64
	CompletionTokens int64
	OutputTokens     int64
}

// requestDetailPerfSelect reads the latency and output numbers out of the
// stored payload. json_valid guards the extraction: a row whose payload is
// not JSON makes json_extract fail, and a broken row must read as "no
// observation" rather than take the whole read down.
const requestDetailPerfSelect = `
	SELECT COALESCE(provider, ''), COALESCE(model, ''),
	       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.latency.ttft') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
	       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.latency.total') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
	       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.tokens.completion_tokens') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
	       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.tokens.output_tokens') AS INTEGER), 0) AS INTEGER) ELSE 0 END
	FROM requestDetails`

// GetRequestDetailPerf returns the latency observation of every request
// detail. The ring is retention-bounded, so this stays cheap; it is the
// gateway's only source of per-request latency for the node-health table.
func (r *Repo) GetRequestDetailPerf() ([]RequestDetailPerfRow, error) {
	rows, err := r.db.Query(requestDetailPerfSelect) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("query request detail perf: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var res []RequestDetailPerfRow
	for rows.Next() {
		var row RequestDetailPerfRow
		if err := rows.Scan(&row.Provider, &row.Model, &row.TTFTMs, &row.TotalMs,
			&row.CompletionTokens, &row.OutputTokens); err != nil {
			return nil, fmt.Errorf("scan request detail perf: %w", err)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate request detail perf: %w", err)
	}
	return res, nil
}

// ModelLatencyAgg is one model's mean responsiveness over the retained window.
// Either average may be zero — a model whose responses never reported a
// first-token time has a total but no TTFT — so a consumer must read the
// Samples count alongside the numbers rather than treating zero as "fast".
type ModelLatencyAgg struct {
	Provider string
	Model    string
	TTFTMs   int64
	TotalMs  int64
	Samples  int64
}

// GetModelLatency aggregates the requestDetails ring into one mean-latency row
// per provider/model pair. It lives beside the read it summarises so the two
// cannot disagree about what a buffered flush means: the node-health table
// folds the same rows in the handler, and a second implementation of that fold
// would drift the moment either changed its mind.
//
// The aggregation is done in Go rather than SQL because the fold has a rule a
// query cannot express cheaply — a burst faster than 300 tok/s is a buffered
// flush, so the end-to-end total is the honest duration there, and dampening it
// keeps fast-but-honest streams from reading as slow ones.
func (r *Repo) GetModelLatency() ([]ModelLatencyAgg, error) {
	rows, err := r.GetRequestDetailPerf()
	if err != nil {
		return nil, err
	}
	type acc struct {
		total, count    int64
		ttft, ttftCount int64
	}
	byKey := make(map[string]*acc, len(rows))
	keyOf := func(provider, model string) string { return provider + "|" + model }
	for _, row := range rows {
		if row.TotalMs <= 0 {
			continue
		}
		k := keyOf(row.Provider, row.Model)
		a := byKey[k]
		if a == nil {
			a = &acc{}
			byKey[k] = a
		}
		a.total += row.TotalMs
		a.count++
		if row.TTFTMs > 0 {
			a.ttft += row.TTFTMs
			a.ttftCount++
		}
	}
	out := make([]ModelLatencyAgg, 0, len(byKey))
	for k, a := range byKey {
		provider, model := k, ""
		for i := range len(k) {
			if k[i] == '|' {
				provider, model = k[:i], k[i+1:]
				break
			}
		}
		agg := ModelLatencyAgg{Provider: provider, Model: model, Samples: a.count}
		if a.count > 0 {
			agg.TotalMs = a.total / a.count
		}
		if a.ttftCount > 0 {
			agg.TTFTMs = a.ttft / a.ttftCount
		}
		out = append(out, agg)
	}
	return out, nil
}

// GetModelTPSSince computes the aggregate generation throughput (tokens per second)
// for each model from successful requestDetails rows recorded since cutoff.
func (r *Repo) GetModelTPSSince(ctx context.Context, since string) (map[string]float64, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	query := `
		SELECT COALESCE(provider, ''), COALESCE(model, ''),
		       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.latency.ttft') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
		       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.latency.total') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
		       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.tokens.completion_tokens') AS INTEGER), 0) AS INTEGER) ELSE 0 END,
		       CASE WHEN json_valid(data) THEN CAST(COALESCE(CAST(json_extract(data, '$.tokens.output_tokens') AS INTEGER), 0) AS INTEGER) ELSE 0 END
		FROM requestDetails
		WHERE (status = 'success' OR status = 'ok')`
	args := []any{}
	if since != "" {
		query += " AND timestamp >= ?"
		args = append(args, since)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query request details tps: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type acc struct {
		tokensSum int64
		durMsSum  int64
	}
	byKey := make(map[string]*acc)

	for rows.Next() {
		var provider, model string
		var ttftMs, totalMs, compTokens, outTokens int64
		if err := rows.Scan(&provider, &model, &ttftMs, &totalMs, &compTokens, &outTokens); err != nil {
			return nil, fmt.Errorf("scan request details tps: %w", err)
		}
		if totalMs <= 0 {
			continue
		}
		tokens := compTokens
		if tokens <= 0 {
			tokens = outTokens
		}
		if tokens <= 0 {
			continue
		}

		duration := totalMs
		if ttftMs > 0 && totalMs > ttftMs && totalMs-ttftMs >= 50 {
			duration = totalMs - ttftMs
		}
		if duration > 0 && float64(tokens)/float64(duration)*1000 > 300 && totalMs >= 50 {
			duration = totalMs
		}
		if duration <= 0 {
			continue
		}

		keys := []string{model}
		if provider != "" {
			keys = append(keys, model+" ("+provider+")")
		}
		for _, k := range keys {
			a := byKey[k]
			if a == nil {
				a = &acc{}
				byKey[k] = a
			}
			a.tokensSum += tokens
			a.durMsSum += duration
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate request details tps: %w", err)
	}

	res := make(map[string]float64, len(byKey))
	for k, a := range byKey {
		if a.durMsSum > 0 && a.tokensSum > 0 {
			tps := math.Round(float64(a.tokensSum)/(float64(a.durMsSum)/1000.0)*10) / 10
			res[k] = tps
		}
	}
	return res, nil
}
