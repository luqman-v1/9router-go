package db

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Credential expiration registry (issue #2679), the Go port of OmniRoute's
// src/domain/providerExpiration.ts: per-connection expiry tracking so an
// OAuth token, subscription or credit balance that is about to lapse surfaces
// on the dashboard before traffic starts failing with 401/402.

// Expiry types: what kind of credential carries the tracked expiry.
const (
	ExpiryTypeOAuthToken    = "oauth_token"
	ExpiryTypeSubscription  = "subscription"
	ExpiryTypeAPICredits    = "api_credits"
	ExpiryTypeFreeTierReset = "free_tier_reset"
)

// Expiry statuses, derived from expiresAt and alertDays.
const (
	ExpiryStatusActive       = "active"
	ExpiryStatusExpiringSoon = "expiring_soon"
	ExpiryStatusExpired      = "expired"
	ExpiryStatusUnknown      = "unknown"
)

// DefaultConnectionAlertDays is the alert lead time when alertDays is unset,
// matching OmniRoute's default.
const DefaultConnectionAlertDays = 7

// IsValidConnectionExpiryType reports whether t is one of the four tracked
// expiry types. The empty string is not an expiry type: it means "not
// tracked" and is how the update endpoint clears the field.
func IsValidConnectionExpiryType(t string) bool {
	switch t {
	case ExpiryTypeOAuthToken, ExpiryTypeSubscription, ExpiryTypeAPICredits, ExpiryTypeFreeTierReset:
		return true
	}
	return false
}

// ConnectionExpiryStatus derives the OmniRoute status from a tracked expiry
// date: unset or unparseable is unknown (never a faked date), at-or-before
// now is expired, anything within the alert window (alertDays, default 7) is
// expiring_soon, and the rest is active.
func ConnectionExpiryStatus(expiresAt *string, alertDays *int, now time.Time) string {
	if expiresAt == nil || *expiresAt == "" {
		return ExpiryStatusUnknown
	}
	expiry, err := time.Parse(time.RFC3339, *expiresAt)
	if err != nil {
		return ExpiryStatusUnknown
	}
	if !now.Before(expiry) {
		return ExpiryStatusExpired
	}
	days := DefaultConnectionAlertDays
	if alertDays != nil {
		days = *alertDays
	}
	if expiry.Sub(now) <= time.Duration(days)*24*time.Hour {
		return ExpiryStatusExpiringSoon
	}
	return ExpiryStatusActive
}

// ConnectionExpiryUpdate carries the registry fields one write may change.
// A nil field is left untouched; a pointer to "" is a deliberate clear
// (expiryType "" and expiresAt "" read as untracked/unknown). StampCheck
// records a verification of the credential as of now.
type ConnectionExpiryUpdate struct {
	ExpiryType *string
	ExpiresAt  *string
	AlertDays  *int
	Note       *string
	StampCheck bool
}

// UpdateConnectionExpiry writes the registry columns of one connection. The
// registry is metadata about the credential, not rotation state, so it does
// not bump updatedAt: the connection must not jump the rotation order
// (connectionSortOrder tie-breaks on updatedAt) because an operator annotated
// it, and MergeReconnectOAuthData's guarded writes key on other columns.
func (r *Repo) UpdateConnectionExpiry(ctx context.Context, id string, u ConnectionExpiryUpdate) error {
	var sets []string
	var args []any
	if u.ExpiryType != nil {
		sets = append(sets, "expiryType = ?")
		args = append(args, *u.ExpiryType)
	}
	if u.ExpiresAt != nil {
		sets = append(sets, "expiresAt = ?")
		args = append(args, *u.ExpiresAt)
	}
	if u.AlertDays != nil {
		sets = append(sets, "alertDays = ?")
		args = append(args, *u.AlertDays)
	}
	if u.Note != nil {
		sets = append(sets, "note = ?")
		args = append(args, *u.Note)
	}
	if u.StampCheck {
		sets = append(sets, "lastChecked = ?")
		args = append(args, nowUTC())
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	res, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return fmt.Errorf("update connection expiry %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("update connection expiry %s: no such connection", id)
	}
	return nil
}

// ConnectionExpiryRow is one connection's registry read: identity plus the
// expiry fields, with no credential data — the summary endpoint serves it to
// any caller the connections list already serves.
type ConnectionExpiryRow struct {
	ID          string
	Provider    string
	Name        *string
	ExpiresAt   *string
	ExpiryType  string
	AlertDays   *int
	LastChecked *string
	Note        *string
}

// ListConnectionExpirations reads the registry for every connection. The
// expiry status is derived at read time (time has moved since the write), so
// the row carries the stored fields only.
func (r *Repo) ListConnectionExpirations(ctx context.Context) ([]ConnectionExpiryRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, provider, name, expiresAt, expiryType, alertDays, lastChecked, note
		 FROM providerConnections`)
	if err != nil {
		return nil, fmt.Errorf("list connection expirations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []ConnectionExpiryRow
	for rows.Next() {
		var row ConnectionExpiryRow
		var expiresAtVal, expiryTypeVal, lastCheckedVal, noteVal sql.NullString
		var alertDaysVal sql.NullInt64
		if err := rows.Scan(&row.ID, &row.Provider, &row.Name,
			&expiresAtVal, &expiryTypeVal, &alertDaysVal, &lastCheckedVal, &noteVal); err != nil {
			return nil, fmt.Errorf("list connection expirations: scan: %w", err)
		}
		if expiresAtVal.Valid && expiresAtVal.String != "" {
			row.ExpiresAt = &expiresAtVal.String
		}
		if expiryTypeVal.Valid {
			row.ExpiryType = expiryTypeVal.String
		}
		if alertDaysVal.Valid {
			days := int(alertDaysVal.Int64)
			row.AlertDays = &days
		}
		if lastCheckedVal.Valid && lastCheckedVal.String != "" {
			row.LastChecked = &lastCheckedVal.String
		}
		if noteVal.Valid && noteVal.String != "" {
			row.Note = &noteVal.String
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list connection expirations: %w", err)
	}

	// OmniRoute's rollup order: expired first, then expiring_soon, active,
	// unknown; ties break on the soonest expiry, then the id, so the order is
	// stable for the badge.
	rank := map[string]int{
		ExpiryStatusExpired: 0, ExpiryStatusExpiringSoon: 1, ExpiryStatusActive: 2, ExpiryStatusUnknown: 3,
	}
	statusOf := func(row *ConnectionExpiryRow) string {
		return ConnectionExpiryStatus(row.ExpiresAt, row.AlertDays, time.Now().UTC())
	}
	secsOf := func(row *ConnectionExpiryRow) int64 {
		if row.ExpiresAt == nil {
			return 1 << 62
		}
		if t, err := time.Parse(time.RFC3339, *row.ExpiresAt); err == nil {
			return t.Unix()
		}
		return 1 << 62
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := rank[statusOf(&out[i])], rank[statusOf(&out[j])]
		if ri != rj {
			return ri < rj
		}
		si, sj := secsOf(&out[i]), secsOf(&out[j])
		if si != sj {
			return si < sj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
