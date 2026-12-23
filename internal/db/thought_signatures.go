package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var thoughtSignatureTables = []tableDef{
	{
		name: "thoughtSignatures",
		columns: [][2]string{
			{"key", "TEXT PRIMARY KEY"},
			{"signature", "TEXT NOT NULL"},
			{"family", "TEXT NOT NULL DEFAULT ''"},
			{"expiresAt", "TEXT NOT NULL"},
			{"updatedAt", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_ts_expires ON thoughtSignatures(expiresAt)",
		},
	},
}

// EnsureThoughtSignatureTables creates the persistent signature table. Exported
// so a test fixture that builds only part of the schema still gets the shape
// the runtime queries.
func EnsureThoughtSignatureTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("thought signature tables: nil db")
	}
	for _, t := range thoughtSignatureTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// ThoughtSignatureRow is one persisted signature.
type ThoughtSignatureRow struct {
	Key       string
	Signature string
	Family    string
	ExpiresAt time.Time
}

func (r *Repo) SaveThoughtSignature(ctx context.Context, key, signature, family string, expiresAt time.Time) error {
	if key == "" || signature == "" {
		return fmt.Errorf("save thought signature: key and signature are required")
	}
	_, err := r.db.ExecContext(
		ctx,
		`INSERT INTO thoughtSignatures(key, signature, family, expiresAt, updatedAt) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET signature = excluded.signature, family = excluded.family,
		     expiresAt = excluded.expiresAt, updatedAt = excluded.updatedAt`,
		key, signature, family, expiresAt.UTC().Format(time.RFC3339), nowUTC(),
	)
	if err != nil {
		return fmt.Errorf("save thought signature: %w", err)
	}
	return nil
}

func (r *Repo) GetThoughtSignature(ctx context.Context, key string) (*ThoughtSignatureRow, error) {
	var (
		row     ThoughtSignatureRow
		expires string
	)
	err := r.db.QueryRowContext(
		ctx,
		`SELECT key, signature, family, expiresAt FROM thoughtSignatures
		 WHERE key = ? AND expiresAt > ? LIMIT 1`,
		key, nowUTC(),
	).Scan(&row.Key, &row.Signature, &row.Family, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get thought signature: %w", err)
	}
	row.ExpiresAt, err = time.Parse(time.RFC3339, expires)
	if err != nil {
		return nil, fmt.Errorf("get thought signature: parse expiry: %w", err)
	}
	return &row, nil
}

func (r *Repo) LoadThoughtSignatures(ctx context.Context, limit int) ([]ThoughtSignatureRow, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT key, signature, family, expiresAt FROM thoughtSignatures
		 WHERE expiresAt > ? ORDER BY updatedAt DESC, key DESC LIMIT ?`,
		nowUTC(), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("load thought signatures: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ThoughtSignatureRow, 0, 64)
	for rows.Next() {
		var (
			row     ThoughtSignatureRow
			expires string
		)
		if err := rows.Scan(&row.Key, &row.Signature, &row.Family, &expires); err != nil {
			return nil, fmt.Errorf("load thought signatures: %w", err)
		}
		row.ExpiresAt, err = time.Parse(time.RFC3339, expires)
		if err != nil {
			return nil, fmt.Errorf("load thought signatures: parse expiry: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load thought signatures: %w", err)
	}
	return out, nil
}

func (r *Repo) TrimThoughtSignatures(ctx context.Context, keep int) (int64, error) {
	if keep < 0 {
		keep = 0
	}
	res, err := r.db.ExecContext(
		ctx,
		`DELETE FROM thoughtSignatures WHERE key IN (
			SELECT key FROM thoughtSignatures
			ORDER BY updatedAt DESC, key DESC
			LIMIT -1 OFFSET ?
		)`, keep,
	)
	if err != nil {
		return 0, fmt.Errorf("trim thought signatures: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("trim thought signatures: %w", err)
	}
	return n, nil
}

func (r *Repo) PruneThoughtSignatures(ctx context.Context, now time.Time) (int64, error) {
	res, err := r.db.ExecContext(
		ctx,
		`DELETE FROM thoughtSignatures WHERE expiresAt <= ?`,
		now.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return 0, fmt.Errorf("prune thought signatures: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune thought signatures: %w", err)
	}
	return n, nil
}
