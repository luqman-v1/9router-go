package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Trust-event kinds and levels. The kinds are the closed set the generic
// dashboard intake accepts (pro's whitelist); levels are the three values the
// bell styles.
const (
	TrustEventKindQuota        = "quota"
	TrustEventKindSecurity     = "security"
	TrustEventKindFailedRequst = "failed-request"
	TrustEventKindJob          = "job"

	TrustEventLevelInfo     = "info"
	TrustEventLevelWarn     = "warn"
	TrustEventLevelCritical = "critical"
)

// TrustEventIntakeKinds is the closed set POST /api/notifications action=event
// accepts, so the intake is not a free-form spam hole for arbitrary kinds.
func TrustEventIntakeKinds() []string {
	return []string{TrustEventKindQuota, TrustEventKindFailedRequst, TrustEventKindSecurity, TrustEventKindJob}
}

// TrustEvent is one row of the inbox. Subject and detail are nullable on the
// wire (null, not "") the way Pro's API returns them; read is a real bool.
type TrustEvent struct {
	ID        int64   `json:"id"`
	Kind      string  `json:"kind"`
	Level     string  `json:"level"`
	Subject   *string `json:"subject"`
	Title     string  `json:"title"`
	Detail    *string `json:"detail"`
	CreatedAt string  `json:"createdAt"`
	Read      bool    `json:"read"`
}

const (
	quotaWarnRatioNum = 80
	quotaWarnRatioDen = 100
)

const repeatedFailedSigninsThreshold = 5

func quotaPressureLevel(used, cap int64) string {
	if cap <= 0 {
		return ""
	}
	if used >= cap {
		return TrustEventLevelCritical
	}
	if used*quotaWarnRatioDen >= cap*quotaWarnRatioNum {
		return TrustEventLevelWarn
	}
	return ""
}

func (r *Repo) RecordTrustEvent(ctx context.Context, ev TrustEvent) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("trust events: nil repo")
	}
	if ev.Kind == "" || ev.Title == "" {
		return 0, errors.New("trust events: kind and title are required")
	}
	if ev.Level == "" {
		ev.Level = TrustEventLevelInfo
	}
	var existing int64
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM trustEvents WHERE kind = ? AND COALESCE(subject, '') = ? AND level = ? AND read = ? ORDER BY id DESC LIMIT 1`,
		ev.Kind, ev.Subject, ev.Level, false,
	).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("trust events: dedupe read: %w", err)
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO trustEvents(kind, level, subject, title, detail, createdAt, read) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		ev.Kind, ev.Level, ev.Subject, ev.Title, ev.Detail, time.Now().UTC().Format(time.RFC3339), false,
	); err != nil {
		return 0, fmt.Errorf("trust events: insert: %w", err)
	}
	// The id comes back through the row's own triple: last_insert_rowid is
	// SQLite-only and pgx does not answer LastInsertId. The row just inserted
	// is the newest unread one for the triple. The subject binds as the empty
	// string when it is nil: the column stores NULL and
	// COALESCE(subject, '') = NULL never matches, while the dedupe read above
	// keeps its NULL binding — that asymmetry is what lets a nil-subject
	// event record a fresh row instead of deduping (pinned by
	// TestListTrustEventsFiltersAndOrders).
	subjectKey := ""
	if ev.Subject != nil {
		subjectKey = *ev.Subject
	}
	var id int64
	if err := r.db.QueryRowContext(ctx,
		`SELECT id FROM trustEvents WHERE kind = ? AND COALESCE(subject, '') = ? AND level = ? AND read = ? ORDER BY id DESC LIMIT 1`,
		ev.Kind, subjectKey, ev.Level, false,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("trust events: insert id: %w", err)
	}
	return id, nil
}

func (r *Repo) RecordQuotaPressure(ctx context.Context, subject string, used, cap int64, budgetKind string) {
	if r == nil || r.db == nil || subject == "" || budgetKind == "" {
		return
	}
	level := quotaPressureLevel(used, cap)
	if level == "" {
		// The clear runs on every below-threshold request for a budgeted
		// subject, so pay the write only when an unread event actually
		// exists: an unconditional UPDATE would take the SQLite write lock
		// per request for nothing.
		present, err := r.hasUnreadTrustSubject(ctx, TrustEventKindQuota, subject)
		if err != nil || !present {
			return
		}
		_, _ = r.ClearTrustSubject(ctx, TrustEventKindQuota, subject)
		return
	}
	pct := used * 100 / cap
	title := fmt.Sprintf("%s at %d%% of its %s cap (%d/%d)", subject, pct, budgetKind, used, cap)
	if level == TrustEventLevelCritical {
		title = fmt.Sprintf("%s hit its %s cap (%d/%d)", subject, budgetKind, used, cap)
	}
	_, _ = r.RecordTrustEvent(ctx, TrustEvent{
		Kind:    TrustEventKindQuota,
		Level:   level,
		Subject: &subject,
		Title:   title,
		Detail:  ptrText("Budget kind: " + budgetKind + "."),
	})
}

func (r *Repo) RecordRepeatedFailedSignins(ctx context.Context, ip string, fails int) {
	if r == nil || r.db == nil || ip == "" || fails < repeatedFailedSigninsThreshold {
		return
	}
	_, _ = r.RecordTrustEvent(ctx, TrustEvent{
		Kind:    TrustEventKindSecurity,
		Level:   TrustEventLevelCritical,
		Subject: &ip,
		Title:   fmt.Sprintf("Repeated failed sign-ins from %s", ip),
		Detail:  ptrText("5+ failed sign-ins in the last hour — check whether this IP is yours."),
	})
}

func (r *Repo) ListTrustEvents(ctx context.Context, unreadOnly bool, limit int) ([]TrustEvent, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("trust events: nil repo")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	q := `SELECT id, kind, level, subject, title, detail, createdAt, read FROM trustEvents`
	args := []any{}
	if unreadOnly {
		q += ` WHERE read = ?`
		args = append(args, false)
	}
	q += ` ORDER BY createdAt DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("trust events: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]TrustEvent, 0)
	for rows.Next() {
		var ev TrustEvent
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Level, &ev.Subject, &ev.Title, &ev.Detail, &ev.CreatedAt, &ev.Read); err != nil {
			return nil, fmt.Errorf("trust events: scan: %w", err)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (r *Repo) TrustUnreadCount(ctx context.Context) (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("trust events: nil repo")
	}
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM trustEvents WHERE read = ?`, false).Scan(&n); err != nil {
		return 0, fmt.Errorf("trust events: unread count: %w", err)
	}
	return n, nil
}

func (r *Repo) MarkTrustEventRead(ctx context.Context, id int64) (bool, error) {
	if r == nil || r.db == nil {
		return false, errors.New("trust events: nil repo")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE trustEvents SET read = ? WHERE id = ?`, true, id)
	if err != nil {
		return false, fmt.Errorf("trust events: mark read: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("trust events: mark read rows: %w", err)
	}
	return n > 0, nil
}

func (r *Repo) MarkAllTrustEventsRead(ctx context.Context) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("trust events: nil repo")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE trustEvents SET read = ? WHERE read = ?`, true, false)
	if err != nil {
		return 0, fmt.Errorf("trust events: mark all read: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("trust events: mark all read rows: %w", err)
	}
	return n, nil
}

func (r *Repo) ClearTrustSubject(ctx context.Context, kind, subject string) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("trust events: nil repo")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE trustEvents SET read = ? WHERE kind = ? AND COALESCE(subject, '') = ? AND read = ?`,
		true, kind, subject, false,
	)
	if err != nil {
		return 0, fmt.Errorf("trust events: clear subject: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("trust events: clear subject rows: %w", err)
	}
	return n, nil
}

func (r *Repo) hasUnreadTrustSubject(ctx context.Context, kind, subject string) (bool, error) {
	// The literal is read as an integer, not a bool: PostgreSQL hands back an
	// integer for SELECT 1 and would reject an int-to-bool scan.
	var present int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM trustEvents WHERE kind = ? AND COALESCE(subject, '') = ? AND read = ? LIMIT 1`,
		kind, subject, false,
	).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("trust events: unread presence: %w", err)
	}
	return present == 1, nil
}

func ptrText(s string) *string { return &s }
