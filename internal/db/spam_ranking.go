package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Per-request spam capture (issue #2661, behaviour ported from 9router-pro
// v0.5.109-pro.29). Every served /v1 request leaves one row naming the caller
// (the real client IP under the same trust rules the blocklist enforces with),
// the display-only country, the masked client key and how the request ended.
// The spam ranking aggregates this table over a selectable window; retention
// prunes it on the timer loop (usage_retention_loop.go).
//
// Masked keys only: callers must pass handlerutil.MaskAPIKey's output. A full
// key never enters this table, so no reader can leak one.
//
// The capture is never a synchronous per-request INSERT: the success path
// writes inside WriteUsageBundle's transaction and the failure path inside the
// off-path usage writer, so the response goroutine pays neither a round-trip
// nor a commit for it.

// SpamRequestInsert is one capture row. Ts is unix micros, the audit_log
// convention, so window comparisons stay integer-side on both engines.
type SpamRequestInsert struct {
	Ts         int64
	ClientIP   string
	Country    string
	MaskedKey  string
	Status     string
	StatusCode int
}

const spamInsert = `INSERT INTO spam_requests (ts, client_ip, country, masked_key, status, status_code)
	VALUES (?, ?, ?, ?, ?, ?)`

// InsertSpamRequestTx runs INSIDE WriteUsageBundle's transaction, so a usage
// row and its capture row always move together.
func InsertSpamRequestTx(ctx context.Context, tx *sql.Tx, s SpamRequestInsert) error {
	if _, err := tx.ExecContext(ctx, spamInsert, s.Ts, s.ClientIP, s.Country, s.MaskedKey, s.Status, s.StatusCode); err != nil {
		return fmt.Errorf("insert spam request: %w", err)
	}
	return nil
}

// InsertSpamRequest writes one capture row on its own. The failure path uses
// it: LogFailure has no bundle transaction, and its insert already runs on the
// off-path usage writer. Detached context, like the other retention/write
// helpers here — the caller's request context is gone by the time the worker
// runs the job.
func (r *Repo) InsertSpamRequest(s SpamRequestInsert) error {
	_, err := r.db.ExecContext(context.Background(), spamInsert, s.Ts, s.ClientIP, s.Country, s.MaskedKey, s.Status, s.StatusCode)
	if err != nil {
		return fmt.Errorf("insert spam request: %w", err)
	}
	return nil
}

// SpamPeriodWindow maps a ranking period to a start boundary in unix micros.
// "all" is 0: no lower bound.
func SpamPeriodWindow(period string, now time.Time) int64 {
	switch period {
	case "24h":
		return now.Add(-24 * time.Hour).UnixMicro()
	case "30d":
		return now.Add(-30 * 24 * time.Hour).UnixMicro()
	case "7d":
		return now.Add(-7 * 24 * time.Hour).UnixMicro()
	default: // "all" and anything the handler let through
		return 0
	}
}

// SpamIPRow is one ranked client IP: volume first, then errors, then 429s —
// the same ordering Pro's ranking uses.
type SpamIPRow struct {
	IP         string   `json:"ip"`
	Country    string   `json:"country"`
	Requests   int64    `json:"requests"`
	Errors     int64    `json:"errors"`
	Rate429    int64    `json:"rate429"`
	UniqueKeys int64    `json:"uniqueKeys"`
	Keys       []string `json:"keys"`
	FirstSeen  int64    `json:"firstSeen"`
	LastSeen   int64    `json:"lastSeen"`
}

// SpamKeyRow is one ranked masked client key.
type SpamKeyRow struct {
	MaskedKey string `json:"apiKeyMasked"`
	Requests  int64  `json:"requests"`
	Errors    int64  `json:"errors"`
	Rate429   int64  `json:"rate429"`
	UniqueIPs int64  `json:"uniqueIps"`
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen"`
}

// SpamTotals is the window's headline counters.
type SpamTotals struct {
	Requests   int64 `json:"requests"`
	Errors     int64 `json:"errors"`
	Rate429    int64 `json:"rate429"`
	UniqueIPs  int64 `json:"uniqueIps"`
	UniqueKeys int64 `json:"uniqueKeys"`
}

// SpamRanking is the windowed aggregation the endpoint spreads into its
// payload: {byIp, byKey, totals} — the same shape Pro's getSpamRanking returns.
type SpamRanking struct {
	ByIP   []SpamIPRow
	ByKey  []SpamKeyRow
	Totals SpamTotals
}

const spamIPAggregate = `SELECT client_ip,
		MAX(NULLIF(country, '')) AS country,
		COUNT(*) AS requests,
		SUM(CASE WHEN status <> 'success' THEN 1 ELSE 0 END) AS errors,
		SUM(CASE WHEN status_code = 429 THEN 1 ELSE 0 END) AS rate429,
		COUNT(DISTINCT masked_key) AS unique_keys,
		MIN(ts) AS first_seen, MAX(ts) AS last_seen
	FROM spam_requests WHERE ts >= ?
	GROUP BY client_ip
	ORDER BY requests DESC, errors DESC, rate429 DESC, last_seen DESC
	LIMIT ?`

const spamKeyAggregate = `SELECT masked_key,
		COUNT(*) AS requests,
		SUM(CASE WHEN status <> 'success' THEN 1 ELSE 0 END) AS errors,
		SUM(CASE WHEN status_code = 429 THEN 1 ELSE 0 END) AS rate429,
		COUNT(DISTINCT client_ip) AS unique_ips,
		MIN(ts) AS first_seen, MAX(ts) AS last_seen
	FROM spam_requests WHERE ts >= ?
	GROUP BY masked_key
	ORDER BY requests DESC, errors DESC, rate429 DESC, last_seen DESC
	LIMIT ?`

// The per-IP key lists ride one extra pass over the window: which masked keys
// each ranked IP used, highest volume first. Folded in Go and capped per IP,
// so a reseller key shared across many IPs cannot blow the row up.
const spamIPKeys = `SELECT client_ip, masked_key, COUNT(*) AS requests
	FROM spam_requests WHERE ts >= ?
	GROUP BY client_ip, masked_key`

// GetSpamRanking aggregates the capture rows in the window. since <= 0 means
// "all". Rows with no key group under the same local-no-key placeholder Pro's
// aggregation uses.
func (r *Repo) GetSpamRanking(ctx context.Context, since int64, limit int) (SpamRanking, error) {
	out := SpamRanking{ByIP: []SpamIPRow{}, ByKey: []SpamKeyRow{}}
	rows, err := r.db.QueryContext(ctx, spamIPAggregate, since, limit)
	if err != nil {
		return out, fmt.Errorf("spam ranking by ip: %w", err)
	}
	defer func() { _ = rows.Close() }()
	ranked := map[string]bool{}
	for rows.Next() {
		var row SpamIPRow
		var country sql.NullString
		if err := rows.Scan(&row.IP, &country, &row.Requests, &row.Errors, &row.Rate429, &row.UniqueKeys, &row.FirstSeen, &row.LastSeen); err != nil {
			return out, fmt.Errorf("spam ranking by ip: %w", err)
		}
		row.Country = country.String
		row.Keys = []string{}
		out.ByIP = append(out.ByIP, row)
		ranked[row.IP] = true
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("spam ranking by ip: %w", err)
	}

	rows, err = r.db.QueryContext(ctx, spamKeyAggregate, since, limit)
	if err != nil {
		return out, fmt.Errorf("spam ranking by key: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row SpamKeyRow
		if err := rows.Scan(&row.MaskedKey, &row.Requests, &row.Errors, &row.Rate429, &row.UniqueIPs, &row.FirstSeen, &row.LastSeen); err != nil {
			return out, fmt.Errorf("spam ranking by key: %w", err)
		}
		out.ByKey = append(out.ByKey, row)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("spam ranking by key: %w", err)
	}

	if len(out.ByIP) > 0 {
		rows, err = r.db.QueryContext(ctx, spamIPKeys, since)
		if err != nil {
			return out, fmt.Errorf("spam ranking per-ip keys: %w", err)
		}
		defer func() { _ = rows.Close() }()
		const maxKeysPerIP = 10
		perIP := map[string][]keyCount{}
		for rows.Next() {
			var ip, key string
			var n int64
			if err := rows.Scan(&ip, &key, &n); err != nil {
				return out, fmt.Errorf("spam ranking per-ip keys: %w", err)
			}
			if !ranked[ip] || key == "" {
				continue
			}
			perIP[ip] = append(perIP[ip], keyCount{key, n})
		}
		if err := rows.Err(); err != nil {
			return out, fmt.Errorf("spam ranking per-ip keys: %w", err)
		}
		for i := range out.ByIP {
			keys := perIP[out.ByIP[i].IP]
			for a := 1; a < len(keys); a++ { // insertion sort: the lists are tiny
				for b := a; b > 0 && keys[b].n > keys[b-1].n; b-- {
					keys[b], keys[b-1] = keys[b-1], keys[b]
				}
			}
			if len(keys) > maxKeysPerIP {
				keys = keys[:maxKeysPerIP]
			}
			for _, k := range keys {
				out.ByIP[i].Keys = append(out.ByIP[i].Keys, k.key)
			}
		}
	}

	totals, err := r.spamTotals(ctx, since)
	if err != nil {
		return out, err
	}
	out.Totals = totals
	return out, nil
}

type keyCount struct {
	key string
	n   int64
}

const spamTotalsQuery = `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status <> 'success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status_code = 429 THEN 1 ELSE 0 END), 0),
		COUNT(DISTINCT client_ip), COUNT(DISTINCT masked_key)
	FROM spam_requests WHERE ts >= ?`

func (r *Repo) spamTotals(ctx context.Context, since int64) (SpamTotals, error) {
	var t SpamTotals
	err := r.db.QueryRowContext(ctx, spamTotalsQuery, since).
		Scan(&t.Requests, &t.Errors, &t.Rate429, &t.UniqueIPs, &t.UniqueKeys)
	if err != nil {
		return t, fmt.Errorf("spam ranking totals: %w", err)
	}
	return t, nil
}

// SpamRecentRow is one entry of the recent-request log: client IP, country and
// the masked key only — the response can never carry a full key.
type SpamRecentRow struct {
	Ts         int64  `json:"ts"`
	ClientIP   string `json:"clientIp"`
	Country    string `json:"country"`
	MaskedKey  string `json:"apiKeyMasked"`
	Status     string `json:"status"`
	StatusCode int    `json:"statusCode"`
}

const spamRecentQuery = `SELECT ts, client_ip, country, masked_key, status, status_code
	FROM spam_requests ORDER BY id DESC LIMIT ?`

// GetRecentSpamLog returns the newest capture rows, newest first.
func (r *Repo) GetRecentSpamLog(ctx context.Context, limit int) ([]SpamRecentRow, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, spamRecentQuery, limit)
	if err != nil {
		return nil, fmt.Errorf("spam recent log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []SpamRecentRow{}
	for rows.Next() {
		var row SpamRecentRow
		if err := rows.Scan(&row.Ts, &row.ClientIP, &row.Country, &row.MaskedKey, &row.Status, &row.StatusCode); err != nil {
			return nil, fmt.Errorf("spam recent log: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// DefaultSpamRequestRetention keeps one slack window past the longest
// selectable period (30d): rows older than that can never serve a read.
const DefaultSpamRequestRetention = 35 * 24 * time.Hour

// PruneSpamRequests removes capture rows older than cutoff and reports how
// many. Chunked like the other retention deletes, so one pass never holds the
// write lock for the length of a full-table delete.
func (r *Repo) PruneSpamRequests(ctx context.Context, cutoff time.Time) (int64, error) {
	if ctx == nil {
		return 0, fmt.Errorf("spam prune: nil context")
	}
	removed := int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return removed, fmt.Errorf("spam prune: %w", err)
		}
		res, err := r.db.ExecContext(ctx, `DELETE FROM spam_requests WHERE id IN (
			SELECT id FROM spam_requests WHERE ts < ? LIMIT ?
		)`, cutoff.UnixMicro(), retentionChunkSize)
		if err != nil {
			return removed, fmt.Errorf("spam prune: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return removed, fmt.Errorf("spam prune: read deleted count: %w", err)
		}
		removed += affected
		if affected < int64(retentionChunkSize) {
			return removed, nil
		}
	}
}
