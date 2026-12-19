package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Model intelligence scores (issue #2678, port of OmniRoute
// src/lib/db/modelIntelligence.ts): per-model task-fit rows from the synced
// Arena ELO leaderboards (source='arena_elo') and from operator overrides
// (source='user_override'). The resolution order is user_override >
// arena_elo; a model with no row keeps whatever ordering the gateway already
// produces. Query text is engine-neutral (§4.H): upserts ride
// ON CONFLICT DO UPDATE, and the refresh prune cuts on synced_at rather than
// OmniRoute's SQLite-only json_each membership list.

// Intelligence sources this build writes. models_dev_tier (OmniRoute's third
// source) is not ported; reads fold unknown sources last.
const (
	IntelligenceSourceOverride = "user_override"
	IntelligenceSourceArenaElo = "arena_elo"
)

// intelligenceSourceRank orders the resolution: lower wins.
func intelligenceSourceRank(source string) int {
	switch source {
	case IntelligenceSourceOverride:
		return 0
	case IntelligenceSourceArenaElo:
		return 1
	}
	return 2
}

// IntelligenceRefresh is one row of a source refresh. SyncedAt is stamped by
// ApplyIntelligenceRefresh, not by the caller.
type IntelligenceRefresh struct {
	Model     string
	Vendor    string
	Category  string
	Rank      *int64
	Score     float64
	CI        *float64
	Votes     *int64
	License   string
	ExpiresAt *string
}

// ModelIntelligenceEntry is one stored row, as the endpoints list it.
type ModelIntelligenceEntry struct {
	Model     string
	Vendor    string
	Category  string
	Rank      *int64
	Score     float64
	CI        *float64
	Votes     *int64
	License   string
	Source    string
	SyncedAt  string
	ExpiresAt *string
}

// IntelligenceSourceHealth is the per-source aggregate GET /api/intelligence/sync
// reports: row count, newest sync stamp, oldest live expiry.
type IntelligenceSourceHealth struct {
	Count           int64   `json:"count"`
	LastSync        *string `json:"lastSync"`
	OldestExpiresAt *string `json:"oldestExpiresAt"`
}

// intelligenceSyncedAt is the stamp every refresh writes. RFC3339Nano so the
// synced_at-cutoff prune is order-exact: lexicographic order on this shape is
// chronological order, and a same-second re-refresh still cuts the rows it
// replaced.
func intelligenceSyncedAt() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// ApplyIntelligenceRefresh atomically replaces one source's dataset: every
// entry is upserted and every row of that source whose sync stamp predates
// the refresh is pruned, in one transaction — a crash mid-refresh leaves the
// previous dataset whole, and a fetch failure never reaches this function.
func (r *Repo) ApplyIntelligenceRefresh(ctx context.Context, source string, entries []IntelligenceRefresh) (upserted, pruned int64, err error) {
	if len(entries) == 0 {
		// Nothing to write: a refresh that resolved to zero rows keeps the
		// stored dataset (the upstream may just be having a bad day).
		return 0, 0, nil
	}
	stamp := intelligenceSyncedAt()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("intelligence refresh: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	upsertStmt, err := tx.PrepareContext(ctx, `INSERT INTO model_intelligence
		(model, vendor, category, rank, score, ci, votes, license, source, synced_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (model, source, category) DO UPDATE SET
		vendor = excluded.vendor, rank = excluded.rank, score = excluded.score,
		ci = excluded.ci, votes = excluded.votes, license = excluded.license,
		synced_at = excluded.synced_at, expires_at = excluded.expires_at`)
	if err != nil {
		return 0, 0, fmt.Errorf("intelligence refresh: prepare upsert: %w", err)
	}
	defer func() { _ = upsertStmt.Close() }()
	for _, e := range entries {
		if _, err := upsertStmt.ExecContext(ctx,
			e.Model, e.Vendor, e.Category, e.Rank, e.Score, e.CI, e.Votes, e.License,
			source, stamp, e.ExpiresAt,
		); err != nil {
			return 0, 0, fmt.Errorf("intelligence refresh: upsert %s: %w", e.Model, err)
		}
		upserted++
	}
	// The prune is the same transaction: rows of this source stamped before
	// the refresh are the ones the refreshed set no longer carries.
	res, err := tx.ExecContext(ctx,
		`DELETE FROM model_intelligence WHERE source = ? AND synced_at < ?`,
		source, stamp,
	)
	if err != nil {
		return 0, 0, fmt.Errorf("intelligence refresh: prune: %w", err)
	}
	if pruned, err = res.RowsAffected(); err != nil {
		return 0, 0, fmt.Errorf("intelligence refresh: prune count: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("intelligence refresh: commit: %w", err)
	}
	return upserted, pruned, nil
}

// SetUserFitnessOverrideEntry writes one override row (the highest layer of
// the resolution order). Score is clamped to [0,1]; overrides never expire.
func (r *Repo) SetUserFitnessOverrideEntry(ctx context.Context, model, category string, score float64) error {
	if score < 0 {
		score = 0
	} else if score > 1 {
		score = 1
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO model_intelligence
		(model, vendor, category, rank, score, ci, votes, license, source, synced_at, expires_at)
		VALUES (?, '', ?, NULL, ?, NULL, NULL, '', ?, ?, NULL)
		ON CONFLICT (model, source, category) DO UPDATE SET
		score = excluded.score, synced_at = excluded.synced_at, expires_at = NULL`,
		model, category, score, IntelligenceSourceOverride, intelligenceSyncedAt(),
	)
	if err != nil {
		return fmt.Errorf("intelligence override set %s/%s: %w", model, category, err)
	}
	return nil
}

// DeleteUserFitnessOverrideEntry removes one override row; false when absent.
func (r *Repo) DeleteUserFitnessOverrideEntry(ctx context.Context, model, category string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM model_intelligence WHERE model = ? AND source = ? AND category = ?`,
		model, IntelligenceSourceOverride, category,
	)
	if err != nil {
		return false, fmt.Errorf("intelligence override delete %s/%s: %w", model, category, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("intelligence override delete %s/%s: %w", model, category, err)
	}
	return n > 0, nil
}

// DeleteIntelligenceBySource clears a whole source (the DELETE
// /api/intelligence/sync contract: deletable per source). Returns the count.
func (r *Repo) DeleteIntelligenceBySource(ctx context.Context, source string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM model_intelligence WHERE source = ?`, source)
	if err != nil {
		return 0, fmt.Errorf("intelligence delete source %s: %w", source, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("intelligence delete source %s: %w", source, err)
	}
	return n, nil
}

// ListIntelligence returns rows filtered by the given source and/or category
// (either may be empty = no filter), newest sync first.
func (r *Repo) ListIntelligence(ctx context.Context, source, category string) ([]ModelIntelligenceEntry, error) {
	q := `SELECT model, vendor, category, rank, score, ci, votes, license, source, synced_at, expires_at
		FROM model_intelligence WHERE 1=1`
	var args []any
	if source != "" {
		q += ` AND source = ?`
		args = append(args, source)
	}
	if category != "" {
		q += ` AND category = ?`
		args = append(args, category)
	}
	q += ` ORDER BY model ASC, source ASC, category ASC`
	return r.queryIntelligence(ctx, q, args...)
}

// GetIntelligenceScores resolves one category to model → score under the
// precedence order (user_override > arena_elo), folding in Go so the query
// stays a single indexed read usable at ordering time. Expired rows are
// filtered here, so readers never see a stale score.
func (r *Repo) GetIntelligenceScores(ctx context.Context, category string) (map[string]float64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT model, source, score FROM model_intelligence
		WHERE category = ? AND (expires_at IS NULL OR expires_at > ?)`,
		category, time.Now().UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, fmt.Errorf("intelligence scores %s: %w", category, err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]float64)
	ranks := make(map[string]int)
	for rows.Next() {
		var model, source string
		var score float64
		if err := rows.Scan(&model, &source, &score); err != nil {
			return nil, fmt.Errorf("intelligence scores %s: %w", category, err)
		}
		rank := intelligenceSourceRank(source)
		if prevRank, seen := ranks[model]; seen {
			if rank >= prevRank {
				continue
			}
		}
		ranks[model] = rank
		out[model] = score
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("intelligence scores %s: %w", category, err)
	}
	return out, nil
}
func (r *Repo) queryIntelligence(ctx context.Context, q string, args ...any) ([]ModelIntelligenceEntry, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("intelligence list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ModelIntelligenceEntry
	for rows.Next() {
		e, err := scanIntelligence(rows)
		if err != nil {
			return nil, fmt.Errorf("intelligence list: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("intelligence list: %w", err)
	}
	return out, nil
}

// scanIntelligence scans one row into an entry using the shared column order.
func scanIntelligence(row rowScanner) (ModelIntelligenceEntry, error) {
	var (
		e         ModelIntelligenceEntry
		rank      sql.NullInt64
		ci        sql.NullFloat64
		votes     sql.NullInt64
		expiresAt sql.NullString
	)
	if err := row.Scan(&e.Model, &e.Vendor, &e.Category, &rank, &e.Score, &ci, &votes, &e.License, &e.Source, &e.SyncedAt, &expiresAt); err != nil {
		return e, err
	}
	if rank.Valid {
		v := rank.Int64
		e.Rank = &v
	}
	if ci.Valid {
		v := ci.Float64
		e.CI = &v
	}
	if votes.Valid {
		v := votes.Int64
		e.Votes = &v
	}
	if expiresAt.Valid {
		v := expiresAt.String
		e.ExpiresAt = &v
	}
	return e, nil
}

// GetLatestIntelligenceSync returns the newest synced_at for a source, or ""
// when the source has no rows — the freshness guard's read.
func (r *Repo) GetLatestIntelligenceSync(ctx context.Context, source string) (string, error) {
	var latest sql.NullString
	if err := r.db.QueryRowContext(ctx,
		`SELECT MAX(synced_at) FROM model_intelligence WHERE source = ?`, source,
	).Scan(&latest); err != nil {
		return "", fmt.Errorf("intelligence latest sync %s: %w", source, err)
	}
	return latest.String, nil
}

// GetIntelligenceSourcesHealth aggregates every source's row count, newest
// sync stamp and oldest live expiry. Sources with no rows answer zero
// entries so callers never handle absence.
func (r *Repo) GetIntelligenceSourcesHealth(ctx context.Context) (map[string]IntelligenceSourceHealth, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT source, COUNT(*), MAX(synced_at), MIN(expires_at)
		FROM model_intelligence GROUP BY source`)
	if err != nil {
		return nil, fmt.Errorf("intelligence health: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]IntelligenceSourceHealth{
		IntelligenceSourceArenaElo: {Count: 0, LastSync: nil, OldestExpiresAt: nil},
		IntelligenceSourceOverride: {Count: 0, LastSync: nil, OldestExpiresAt: nil},
	}
	for rows.Next() {
		var (
			source    string
			count     int64
			lastSync  sql.NullString
			oldestExp sql.NullString
		)
		if err := rows.Scan(&source, &count, &lastSync, &oldestExp); err != nil {
			return nil, fmt.Errorf("intelligence health: %w", err)
		}
		h := IntelligenceSourceHealth{Count: count}
		if lastSync.Valid {
			v := lastSync.String
			h.LastSync = &v
		}
		if oldestExp.Valid {
			v := oldestExp.String
			h.OldestExpiresAt = &v
		}
		out[source] = h
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("intelligence health: %w", err)
	}
	return out, nil
}
