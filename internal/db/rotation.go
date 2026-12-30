package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const rotationTimestampFormat = "2006-01-02T15:04:05.000000000Z07:00"

var rotationClock = time.Now

func (r *Repo) TouchConnectionRotation(connectionID string, consecutive int) (string, error) {
	return r.stampConnection(connectionID, consecutive, false)
}

func (r *Repo) UpdateConnectionLastUsed(connectionID string) error {
	_, err := r.stampConnection(connectionID, 0, true)
	return err
}

func (r *Repo) stampConnection(connectionID string, consecutive int, increment bool) (string, error) {
	ctx := context.Background()

	if engineOf(r.db) == EnginePostgres {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return "", fmt.Errorf("stamp connection %s: begin: %w", connectionID, err)
		}
		defer func() { _ = tx.Rollback() }()
		// FOR UPDATE cannot take the lock: aggregates are not allowed in FOR
		// UPDATE, and a row lock on one arbitrary row would not serialise two
		// stampers updating different rows. SHARE ROW EXCLUSIVE is BEGIN
		// IMMEDIATE's twin: every other writer waits, plain readers pass.
		if _, err := tx.ExecContext(ctx, `LOCK TABLE providerConnections IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return "", fmt.Errorf("stamp connection %s: lock table: %w", connectionID, err)
		}
		stamp, err := writeRotationStamp(ctx, tx, connectionID, consecutive, increment)
		if err != nil {
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("stamp connection %s: commit: %w", connectionID, err)
		}
		return stamp, nil
	}

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return "", fmt.Errorf("stamp connection %s: acquire connection: %w", connectionID, err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return "", fmt.Errorf("stamp connection %s: begin: %w", connectionID, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	stamp, err := writeRotationStamp(ctx, conn, connectionID, consecutive, increment)
	if err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", fmt.Errorf("stamp connection %s: commit: %w", connectionID, err)
	}
	committed = true

	return stamp, nil
}

type stampWrite interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func writeRotationStamp(ctx context.Context, w stampWrite, connectionID string, consecutive int, increment bool) (string, error) {
	var previous sql.NullString
	if err := w.QueryRowContext(ctx, `SELECT MAX(lastUsedAt) FROM providerConnections`).Scan(&previous); err != nil {
		return "", fmt.Errorf("stamp connection %s: read stored stamp: %w", connectionID, err)
	}
	stamp := nextRotationStamp(previous.String)

	// MAX is taken over the whole table rather than one provider pool: the
	// selector only ever compares rows of a single pool, so a table-wide
	// maximum is a stricter bound than it needs and needs no extra argument
	// threaded through to keep it that way.
	query := `UPDATE providerConnections SET lastUsedAt = ?, consecutiveUseCount = ? WHERE id = ?`
	args := []any{stamp, consecutive, connectionID}
	if increment {
		query = `UPDATE providerConnections SET lastUsedAt = ?, consecutiveUseCount = COALESCE(consecutiveUseCount, 0) + 1 WHERE id = ?`
		args = []any{stamp, connectionID}
	}
	if _, err := w.ExecContext(ctx, query, args...); err != nil {
		return "", fmt.Errorf("stamp connection %s: write stamp: %w", connectionID, err)
	}
	return stamp, nil
}

func nextRotationStamp(previous string) string {
	now := rotationClock().UTC().Format(rotationTimestampFormat)
	if previous == "" || now > previous {
		return now
	}
	prev, ok := parseRotationStamp(previous)
	if !ok {
		return now
	}
	// One nanosecond on is enough for fixed-width stamps, but not across the
	// legacy format: "…:00Z" sorts *after* "…:00.000000001Z" because '.'
	// (0x2E) beats 'Z' (0x5A), so a nanosecond bump in the same second would
	// still look older than the row it was minted to overtake. Advancing a
	// whole second puts the padded value first, which is the correct order.
	if successor := prev.Add(time.Nanosecond).Format(rotationTimestampFormat); successor > previous {
		return successor
	}
	return prev.Truncate(time.Second).Add(time.Second).Format(rotationTimestampFormat)
}

func parseRotationStamp(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{rotationTimestampFormat, time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// NextRotationStamp mints a stamp without touching a database, for a caller that
// only wants the formatting and tie-breaking guarantee.
func NextRotationStamp(previous string) string {
	return nextRotationStamp(previous)
}
