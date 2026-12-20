package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Trust inbox (issue #2664, 9router-pro v0.5.109-pro.38 trustEvents): a
// durable, per-condition notification store the dashboard bell reads. One
// event per condition (quota pressure on a key, repeated failed sign-ins from
// an IP); while a kind+subject+level event is unread, re-records dedupe into
// it, and clearing the subject marks it read and re-arms the condition so a
// recurrence shows up unread again.
//
// The two producers (quota pressure, repeated failed sign-ins) are best-effort:
// the RecordQuotaPressure / RecordRepeatedFailedSignins wrappers swallow every
// error so a storage problem can never fail the request path that noticed the
// condition. The request path passes a bounded context; these wrappers are the
// only callers allowed to ignore the error.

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

// quotaWarnRatioNum / quotaWarnRatioDen express the 80%-of-cap warn threshold
// in integers, so the comparison never rounds a boundary case the wrong way.
// The threshold is the issue contract (warn at >=80%, critical at cap); Pro's
// source file pins 0.9, and the contract wins.
const (
	quotaWarnRatioNum = 80
	quotaWarnRatioDen = 100
)

// repeatedFailedSigninsThreshold is the per-IP failure count inside the login
// fail window that arms the security event.
const repeatedFailedSigninsThreshold = 5

// quotaPressureLevel maps a spend against its cap onto an event level: warn
// from 80% of the cap, critical at the cap, and "" below the warn threshold
// (the caller clears instead of recording).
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

// RecordTrustEvent records one event, deduplicating on kind+subject+level
// while an unread event for the triple exists: the id of the live unread event
// comes back instead of a new row. Kind and title are required; an empty level
// reads as info.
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

// RecordQuotaPressure mirrors one budget measurement into the inbox: warn from
// 80% of the cap, critical at the cap, any budget kind (usd, tokens, ...).
// Below the warn threshold it clears the subject's unread quota events
// instead, which is what re-arms the condition. Best-effort: errors are
// swallowed, so a storage problem never fails the request that measured the
// budget.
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

// RecordRepeatedFailedSignins records the security/critical event for 5+
// failed sign-ins from one IP inside the login fail window (one hour). The
// caller passes the live failure count; below the threshold it records
// nothing. Best-effort, same rule as RecordQuotaPressure.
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

// ListTrustEvents returns the inbox, newest first. unreadOnly=true reads only
// the bell's unread slice; limit is clamped to [1, 500] like Pro's reader.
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

// TrustUnreadCount reports how many inbox events are unread.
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

// MarkTrustEventRead marks one event read and reports whether the id existed.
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

// MarkAllTrustEventsRead marks every unread event read and returns how many
// rows moved.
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

// ClearTrustSubject marks every unread event of one kind+subject read, which
// is both the operator's dismiss action and what re-arms the producer
// condition.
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

// hasUnreadTrustSubject reports whether an unread event of kind+subject exists.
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

// ptrText is a small helper for the nullable columns; lo.ToPtr would pull the
// samber dependency into a file that needs it exactly twice.
func ptrText(s string) *string { return &s }
