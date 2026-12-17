package dashboard

import (
	"net/http"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

const (
	// maxConnectionNoteLen bounds the operator-facing note the same way
	// maxAPIKeyNoteLen does for keys (issue #2318).
	maxConnectionNoteLen = 500
	// maxConnectionAlertDays caps the alert lead time: anything past a year
	// is not an alert window, it is a typo.
	maxConnectionAlertDays = 365
)

// HandleGetConnectionExpirations handles GET /api/connections/expiration.
// One row per connection in OmniRoute's ProviderExpiration shape (issue
// #2679), sorted expired first, plus the aggregate counts and the soonest
// future expiry a header badge can show. The rows carry no credential data —
// the same surfaces the connections list already serves to this caller class.
func (h *DashboardHandler) HandleGetConnectionExpirations(w http.ResponseWriter, r *http.Request) {
	rows, err := h.Repo.ListConnectionExpirations(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	now := time.Now().UTC()
	out := make([]map[string]any, 0, len(rows))
	counts := map[string]int{
		db.ExpiryStatusActive: 0, db.ExpiryStatusExpiringSoon: 0,
		db.ExpiryStatusExpired: 0, db.ExpiryStatusUnknown: 0,
	}
	var nextEntry any
	var nextAt time.Time
	for i := range rows {
		row := &rows[i]
		status := db.ConnectionExpiryStatus(row.ExpiresAt, row.AlertDays, now)
		alertDays := db.DefaultConnectionAlertDays
		if row.AlertDays != nil {
			alertDays = *row.AlertDays
		}
		connectionName := any(nil)
		if row.Name != nil {
			connectionName = maskConnectionName(*row.Name)
		}
		entry := map[string]any{
			"connectionId":   row.ID,
			"provider":       row.Provider,
			"connectionName": connectionName,
			"expiresAt":      row.ExpiresAt, // unset stays null, never a faked date
			"expiryType":     row.ExpiryType,
			"alertDays":      alertDays,
			"lastChecked":    row.LastChecked,
			"status":         status,
			"note":           row.Note,
		}
		out = append(out, entry)
		counts[status]++
		// nextExpiration: the soonest still-future expiry, OmniRoute semantics.
		if row.ExpiresAt != nil {
			if expiry, perr := time.Parse(time.RFC3339, *row.ExpiresAt); perr == nil && expiry.After(now) {
				if nextEntry == nil || expiry.Before(nextAt) {
					nextEntry, nextAt = entry, expiry
				}
			}
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"rows": out,
		"summary": map[string]any{
			"total":          len(out),
			"active":         counts[db.ExpiryStatusActive],
			"expiringSoon":   counts[db.ExpiryStatusExpiringSoon],
			"expired":        counts[db.ExpiryStatusExpired],
			"unknown":        counts[db.ExpiryStatusUnknown],
			"nextExpiration": nextEntry,
		},
	})
}
