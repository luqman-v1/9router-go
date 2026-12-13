package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"9router/proxy/internal/handlerutil"
)

// GetUsageDaily returns the daily usage JSON data for a given date key.
func (r *Repo) GetUsageDaily(dateKey string) (string, error) {
	var data string
	err := r.db.QueryRow(`SELECT data FROM usageDaily WHERE dateKey = ?`, dateKey).Scan(&data)
	if err != nil {
		return "", fmt.Errorf("get daily usage %s: %w", dateKey, err)
	}
	return data, nil
}

// InsertUsageHistory logs a single request's token usage to the usageHistory table.
//
// clientKey is the CLIENT key that sent the request, masked, and it is what a
// per-key token budget is measured from (#365). It is a trailing variadic so the
// call sites that have no client attribution (migrations, fixtures) keep
// compiling unchanged: only the live request path knows the caller.
func (r *Repo) InsertUsageHistory(provider, model, connectionID, apiKey, endpoint string, promptTokens, completionTokens int, cost float64, status string, totalTokens int, meta string, tokensJSON string, clientKey ...string) error {
	attributedTo := ""
	if len(clientKey) > 0 {
		attributedTo = clientKey[0]
	}
	timestamp := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		timestamp, provider, model, connectionID, apiKey, attributedTo, endpoint, promptTokens, completionTokens, cost, status, tokensJSON, meta,
	)
	if err != nil {
		return fmt.Errorf("insert usage history: %w", err)
	}
	return nil
}

// UpsertUsageDaily inserts or replaces a daily usage aggregation record.
// The data parameter should be a JSON string matching the 9router-go daily aggregation format.
// NOTE: the ON CONFLICT upsert is an atomic full-row replace of the pre-merged
// JSON blob. Merging happens in-process (see handlers/chat/usage.go dailyUsageMu), so
// concurrent writers from MULTIPLE processes can still clobber each other. This
// is documented as single-writer unless the aggregation moves SQL-side.
func (r *Repo) UpsertUsageDaily(dateKey string, data string) error {
	_, err := r.db.Exec(
		`INSERT INTO usageDaily (dateKey, data) VALUES (?, ?) ON CONFLICT(dateKey) DO UPDATE SET data = excluded.data`,
		dateKey, data,
	)
	if err != nil {
		return fmt.Errorf("upsert daily usage %s: %w", dateKey, err)
	}
	return nil
}

// InsertRequestDetail logs a request detail record for the Recent Requests dashboard tab.
func (r *Repo) InsertRequestDetail(id, provider, model, connectionID, status string, data string) error {
	timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	_, err := r.db.Exec(
		`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		id, timestamp, provider, model, connectionID, status, data,
	)
	if err != nil {
		return fmt.Errorf("insert request detail %s: %w", id, err)
	}
	return nil
}

// RequestDetailListRow is one row of the Details table: every value the table
// renders, and nothing else.
//
// The stored payload also carries the request messages and the response body —
// up to MaxLoggedMessages × MaxMessageContentLen plus MaxResponseContentLen
// characters, which measured ~20 KB per row. A page of 20 is 400 KB that the
// table never reads: it shows timestamps, provider, model, latency and token
// counts, and only the View action wants the text. So the list query selects
// those values out of the JSON and the payload stays behind
// GetRequestDetailByID until a row is actually opened.
type RequestDetailListRow struct {
	ID           string
	Timestamp    string
	Provider     string
	Model        string
	ConnectionID string
	Status       string
	LatencyTTFT  int64
	LatencyTotal int64
	TokensJSON   string
	Account      string
	Cost         float64
	Combo        string
	Protocol     string
	LoopWarning  string
}

// requestDetailListSelect pulls the renderable values straight out of the
// stored JSON. The key paths mirror what internal/handlers/chat writes into
// `latency` and `tokens`; json_extract returns NULL for a path a given row does
// not carry, which COALESCE folds to the zero the table already renders for
// "not reported".
const requestDetailListSelect = `
	SELECT id, timestamp, COALESCE(provider, ''), COALESCE(model, ''), COALESCE(connectionId, ''),
	       COALESCE(status, ''),
	       CAST(COALESCE(CAST(json_extract(data, '$.latency.ttft') AS INTEGER), 0) AS INTEGER),
	       CAST(COALESCE(CAST(json_extract(data, '$.latency.total') AS INTEGER), 0) AS INTEGER),
	       COALESCE(json_extract(data, '$.tokens'), '{}'),
	       COALESCE(json_extract(data, '$.account'), ''),
	       COALESCE(CAST(json_extract(data, '$.cost') AS REAL), 0.0),
	       COALESCE(json_extract(data, '$.combo'), ''),
	       COALESCE(json_extract(data, '$.protocol'), ''),
	       COALESCE(json_extract(data, '$.loopWarning'), COALESCE(json_extract(data, '$.anomalies[0].message'), '')),
	       json_valid(data)
	FROM requestDetails
	%s
	ORDER BY timestamp DESC
	LIMIT ? OFFSET ?`

// requestDetailCount counts exactly the rows requestDetailListSelect would page.
// The two share the predicate slot so a windowed page can never report a total
// gathered from outside its window.
const requestDetailCount = `SELECT COUNT(*) FROM requestDetails %s`

// GetRequestDetailsPaged returns one page of collapsed detail rows and the
// total number of recorded requests.
//
// since is the optional timestamp floor behind ?period on the Details tab; an
// empty string reads the whole table.
//
// The count is not allowed to fail quietly. Reporting 0 next to a page that
// does carry rows is the same "zero that means broken" class this reader's
// siblings were fixed for, and it reaches the caller looking like a coherent
// empty page.
func (r *Repo) GetRequestDetailsPaged(ctx context.Context, limit, offset int, since string) ([]RequestDetailListRow, int, error) {
	where := ""
	var args []any
	if since != "" {
		where = "WHERE timestamp >= ?"
		args = append(args, since)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, fmt.Sprintf(requestDetailCount, where), args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count requestDetails: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(requestDetailListSelect, where), append(args, limit, offset)...)
	if err != nil {
		return nil, total, fmt.Errorf("query requestDetails paged: %w", err)
	}
	defer rows.Close()

	res := make([]RequestDetailListRow, 0, limit)
	for rows.Next() {
		var row RequestDetailListRow
		var dataValid any
		if err := rows.Scan(&row.ID, &row.Timestamp, &row.Provider, &row.Model,
			&row.ConnectionID, &row.Status, &row.LatencyTTFT, &row.LatencyTotal, &row.TokensJSON,
			&row.Account, &row.Cost, &row.Combo, &row.Protocol,
			&row.LoopWarning,
			&dataValid); err != nil {
			return nil, total, fmt.Errorf("scan requestDetails: %w", err)
		}
		// A stored `data` that is NULL or not JSON is a broken read, not an
		// empty row. The raw-column query this replaced surfaced that as a scan
		// error; json_extract alone would fold it to the COALESCE defaults above
		// and render the row as a request with zero tokens and no payload, which
		// reads as real data. json_valid separates the two cases in the same pass.
		// SQLite returns 1/0 here, PG's shim returns bool — accept both.
		valid := false
		switch v := dataValid.(type) {
		case bool:
			valid = v
		case int64:
			valid = v != 0
		case float64:
			valid = v != 0
		}
		if !valid {
			return nil, total, fmt.Errorf("requestDetails %s has an unreadable data column", row.ID)
		}
		res = append(res, row)
	}
	if err := rows.Err(); err != nil {
		return nil, total, fmt.Errorf("iterate requestDetails paged: %w", err)
	}
	return res, total, nil
}

// GetRequestDetailByID returns the full stored payload for one request, which
// is what the inspector shows. It is a primary-key lookup, so opening a row
// costs the same whether the table holds ten rows or ten million.
func (r *Repo) GetRequestDetailByID(id string) (string, error) {
	if id == "" {
		return "", fmt.Errorf("get request detail: empty id")
	}
	var data string
	if err := r.db.QueryRow(`SELECT data FROM requestDetails WHERE id = ?`, id).Scan(&data); err != nil {
		return "", fmt.Errorf("get request detail %s: %w", id, err)
	}
	return data, nil
}

// GetRequestDetailsErrorCountSince returns the count of failed requests recorded in requestDetails since cutoff.
func (r *Repo) GetRequestDetailsErrorCountSince(ctx context.Context, since string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM requestDetails WHERE status = 'error' AND timestamp >= ?`, since).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count requestDetails errors since %s: %w", since, err)
	}
	return count, nil
}

// RollupUsageHistoryBeforeDate scans all usageHistory rows strictly older than cutoff,
// aggregates their metrics grouped by calendar day (UTC date), and merges them into
// usageDaily. This guarantees historical metrics are safely captured in daily summaries
// before retention purge deletes the raw rows.
func (r *Repo) RollupUsageHistoryBeforeDate(ctx context.Context, cutoff string) (int, error) {
	if r == nil || r.db == nil {
		return 0, fmt.Errorf("rollup usageHistory: nil repo")
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT timestamp, COALESCE(provider, ''), COALESCE(model, ''), COALESCE(connectionId, ''),
		       COALESCE(apiKey, ''), COALESCE(endpoint, ''), COALESCE(promptTokens, 0),
		       COALESCE(completionTokens, 0), COALESCE(cost, 0.0), COALESCE(tokens, '{}')
		  FROM usageHistory
		 WHERE timestamp < ?
		 ORDER BY timestamp ASC
	`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("query usageHistory before cutoff %s: %w", cutoff, err)
	}
	defer func() { _ = rows.Close() }()

	type dailyAgg struct {
		data map[string]any
	}
	dailyMap := make(map[string]*dailyAgg)
	// skipDaily holds date keys that already have a live usageDaily summary.
	// The request path writes usageDaily in real time on every live request
	// (upsertDailyUsage), so rolling raw usageHistory rows into it again would
	// double-count tokens and requests. Rollup backfills only dates that were
	// missed while the gateway was offline.
	skipDaily := make(map[string]bool)

	for rows.Next() {
		var ts, provider, model, connID, apiKey, endpoint, tokensJSON string
		var prompt, compl int
		var cost float64
		if err := rows.Scan(&ts, &provider, &model, &connID, &apiKey, &endpoint, &prompt, &compl, &cost, &tokensJSON); err != nil {
			return 0, fmt.Errorf("scan usageHistory for rollup: %w", err)
		}

		dateKey := ""
		if len(ts) >= 10 {
			dateKey = ts[:10]
		} else {
			parsed, pErr := time.Parse(time.RFC3339, ts)
			if pErr != nil {
				continue
			}
			dateKey = parsed.UTC().Format("2006-01-02")
		}

		if skipDaily[dateKey] {
			continue
		}
		agg := dailyMap[dateKey]
		if agg == nil {
			existingJSON, err := r.GetUsageDaily(dateKey)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return 0, fmt.Errorf("get daily usage %s before rollup: %w", dateKey, err)
			}
			if existingJSON != "" {
				skipDaily[dateKey] = true
				continue
			}
			agg = &dailyAgg{data: make(map[string]any)}
			dailyMap[dateKey] = agg
		}

		cached := extractCachedTokens(tokensJSON)
		mergeDailyUsageItem(agg.data, provider, model, endpoint, connID, apiKey, prompt, compl, cached, cost)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate usageHistory for rollup: %w", err)
	}

	for dateKey, agg := range dailyMap {
		b, err := json.Marshal(agg.data)
		if err != nil {
			return 0, fmt.Errorf("marshal rollup daily %s: %w", dateKey, err)
		}
		if err := r.UpsertUsageDaily(dateKey, string(b)); err != nil {
			return 0, fmt.Errorf("save rollup daily %s: %w", dateKey, err)
		}
	}

	return len(dailyMap), nil
}

func mergeDailyUsageItem(data map[string]any, provider, model, endpoint, connectionID, apiKey string, promptTokens, completionTokens, cachedTokens int, cost float64) {
	data["requests"] = getMapIntVal(data, "requests") + 1
	data["promptTokens"] = getMapIntVal(data, "promptTokens") + promptTokens
	data["completionTokens"] = getMapIntVal(data, "completionTokens") + completionTokens
	data["cachedTokens"] = getMapIntVal(data, "cachedTokens") + cachedTokens
	data["cost"] = getMapFloatVal(data, "cost") + cost

	data["totalPromptTokens"] = getMapIntVal(data, "totalPromptTokens") + promptTokens
	data["totalCompletionTokens"] = getMapIntVal(data, "totalCompletionTokens") + completionTokens
	data["totalRequests"] = getMapIntVal(data, "totalRequests") + 1

	// byProvider
	byProvider := getNestedMap(data, "byProvider")
	pp := getNestedMap(byProvider, provider)
	pp["requests"] = getMapIntVal(pp, "requests") + 1
	pp["promptTokens"] = getMapIntVal(pp, "promptTokens") + promptTokens
	pp["completionTokens"] = getMapIntVal(pp, "completionTokens") + completionTokens
	pp["cachedTokens"] = getMapIntVal(pp, "cachedTokens") + cachedTokens
	pp["cost"] = getMapFloatVal(pp, "cost") + cost
	byProvider[provider] = pp
	data["byProvider"] = byProvider

	// byModel
	modelKey := model + "|" + provider
	byModel := getNestedMap(data, "byModel")
	mm := getNestedMap(byModel, modelKey)
	mm["requests"] = getMapIntVal(mm, "requests") + 1
	mm["promptTokens"] = getMapIntVal(mm, "promptTokens") + promptTokens
	mm["completionTokens"] = getMapIntVal(mm, "completionTokens") + completionTokens
	mm["cachedTokens"] = getMapIntVal(mm, "cachedTokens") + cachedTokens
	mm["cost"] = getMapFloatVal(mm, "cost") + cost
	if mm["rawModel"] == nil {
		mm["rawModel"] = model
	}
	if mm["provider"] == nil {
		mm["provider"] = provider
	}
	byModel[modelKey] = mm
	data["byModel"] = byModel

	// byApiKey
	apiKeyVal := handlerutil.MaskAPIKey(apiKey)
	if apiKeyVal == "" {
		apiKeyVal = "local-no-key"
	}
	akKey := apiKeyVal + "|" + model + "|" + provider
	byApiKey := getNestedMap(data, "byApiKey")
	ak := getNestedMap(byApiKey, akKey)
	ak["requests"] = getMapIntVal(ak, "requests") + 1
	ak["promptTokens"] = getMapIntVal(ak, "promptTokens") + promptTokens
	ak["completionTokens"] = getMapIntVal(ak, "completionTokens") + completionTokens
	ak["cachedTokens"] = getMapIntVal(ak, "cachedTokens") + cachedTokens
	ak["cost"] = getMapFloatVal(ak, "cost") + cost
	ak["rawModel"] = model
	ak["provider"] = provider
	ak["apiKey"] = apiKeyVal
	byApiKey[akKey] = ak
	data["byApiKey"] = byApiKey

	// byEndpoint
	epKey := endpoint + "|" + model + "|" + provider
	byEndpoint := getNestedMap(data, "byEndpoint")
	ep := getNestedMap(byEndpoint, epKey)
	ep["requests"] = getMapIntVal(ep, "requests") + 1
	ep["promptTokens"] = getMapIntVal(ep, "promptTokens") + promptTokens
	ep["completionTokens"] = getMapIntVal(ep, "completionTokens") + completionTokens
	ep["cachedTokens"] = getMapIntVal(ep, "cachedTokens") + cachedTokens
	ep["cost"] = getMapFloatVal(ep, "cost") + cost
	if ep["endpoint"] == nil {
		ep["endpoint"] = endpoint
	}
	if ep["rawModel"] == nil {
		ep["rawModel"] = model
	}
	if ep["provider"] == nil {
		ep["provider"] = provider
	}
	byEndpoint[epKey] = ep
	data["byEndpoint"] = byEndpoint

	// byAccount
	if connectionID != "" {
		byAccount := getNestedMap(data, "byAccount")
		acc := getNestedMap(byAccount, connectionID)
		acc["requests"] = getMapIntVal(acc, "requests") + 1
		acc["promptTokens"] = getMapIntVal(acc, "promptTokens") + promptTokens
		acc["completionTokens"] = getMapIntVal(acc, "completionTokens") + completionTokens
		acc["cachedTokens"] = getMapIntVal(acc, "cachedTokens") + cachedTokens
		acc["cost"] = getMapFloatVal(acc, "cost") + cost
		if acc["rawModel"] == nil {
			acc["rawModel"] = model
		}
		if acc["provider"] == nil {
			acc["provider"] = provider
		}
		byAccount[connectionID] = acc
		data["byAccount"] = byAccount
	}

	// providers (legacy nested format)
	providers := getNestedMap(data, "providers")
	pd := getNestedMap(providers, provider)
	pd["promptTokens"] = getMapIntVal(pd, "promptTokens") + promptTokens
	pd["completionTokens"] = getMapIntVal(pd, "completionTokens") + completionTokens
	pd["requests"] = getMapIntVal(pd, "requests") + 1

	models := getNestedMap(pd, "models")
	md := getNestedMap(models, model)
	md["promptTokens"] = getMapIntVal(md, "promptTokens") + promptTokens
	md["completionTokens"] = getMapIntVal(md, "completionTokens") + completionTokens
	md["requests"] = getMapIntVal(md, "requests") + 1
	models[model] = md
	pd["models"] = models
	providers[provider] = pd
	data["providers"] = providers
}
