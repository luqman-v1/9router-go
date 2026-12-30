package dashboard

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"9router/proxy/internal/handlerutil"
)

const ledgerDaysCeiling = 36500 // 100 years

var (
	errBadLedgerDays      = errors.New("days must be a positive integer")
	errLedgerDaysTooWide  = errors.New("days exceeds the 100-year ceiling")
	errBadLedgerBefore    = errors.New("before must be an RFC3339 timestamp or YYYY-MM-DD date")
	errLedgerBeforeFuture = errors.New("before must be an instant in the past")
)

type pruneUsageRequest struct {
	// Days keeps ledger rows newer than this many days. It is the primary form:
	// the number the dashboard control already speaks.
	Days *int `json:"days"`
	// Before trims to an explicit instant instead, for a caller that wants an
	// exact boundary rather than "N days from now".
	Before string `json:"before"`
}

func (h *DashboardHandler) HandlePruneUsageHistory(w http.ResponseWriter, r *http.Request) {
	if h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "database repo unavailable")
		return
	}

	retention, err := h.ledgerRetention(r)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if retention <= 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"give ?days (or {\"days\":N}) greater than zero: to keep the ledger forever, set retention to Off instead of pruning")
		return
	}

	if isDryRun(r) {
		rows, cutoff, err := h.Repo.CountExpiredUsageHistory(r.Context(), retention)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to inspect usage history: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"success":     true,
			"dryRun":      true,
			"wouldDelete": rows,
			"cutoff":      cutoff,
		})
		return
	}

	result, err := h.Repo.PruneUsageHistory(r.Context(), retention)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to prune usage history: "+err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":       true,
		"dryRun":        false,
		"pruned":        result.Rows,
		"carriedTokens": result.CarriedTokens,
		"cutoff":        result.Cutoff,
	})
}

func (h *DashboardHandler) ledgerRetention(r *http.Request) (time.Duration, error) {
	days, err := requestedLedgerDays(r)
	if err != nil {
		return 0, err
	}
	if days == 0 {
		if settings, err := h.Repo.GetSettings(); err == nil && settings != nil {
			days = settings.UsageHistoryRetentionDays
		}
	}
	if days == 0 {
		return 0, nil
	}
	return time.Duration(days) * 24 * time.Hour, nil
}

func requestedLedgerDays(r *http.Request) (int, error) {
	if raw := r.URL.Query().Get("days"); raw != "" {
		return parseLedgerDays(raw)
	}
	if raw := r.URL.Query().Get("before"); raw != "" {
		return daysFromBefore(raw)
	}
	var body pruneUsageRequest
	if parsed := decodeOptionalJSON(r, &body); parsed {
		if body.Days != nil {
			if err := validateLedgerDays(*body.Days); err != nil {
				return 0, err
			}
			return *body.Days, nil
		}
		if body.Before != "" {
			return daysFromBefore(body.Before)
		}
	}
	return 0, nil
}

func parseLedgerDays(raw string) (int, error) {
	days, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errBadLedgerDays
	}
	if err := validateLedgerDays(days); err != nil {
		return 0, err
	}
	return days, nil
}

func validateLedgerDays(days int) error {
	if days <= 0 {
		return errBadLedgerDays
	}
	if days > ledgerDaysCeiling {
		return errLedgerDaysTooWide
	}
	return nil
}

func daysFromBefore(before string) (int, error) {
	when, err := time.Parse(time.RFC3339, before)
	if err != nil {
		when, err = time.Parse("2006-01-02", before)
		if err != nil {
			return 0, errBadLedgerBefore
		}
	}
	since := time.Since(when)
	if since <= 0 {
		return 0, errLedgerBeforeFuture
	}
	// A cutoff less than a day in the past rounds to zero, which the caller reads
	// as "not configured" and the handler then refuses with the wrong
	// explanation. One day is the smallest window that means anything here.
	days := max(int(since.Hours()/24), 1)
	if err := validateLedgerDays(days); err != nil {
		return 0, err
	}
	return days, nil
}

func isDryRun(r *http.Request) bool {
	switch r.URL.Query().Get("dryRun") {
	case "1", "true", "yes":
		return true
	}
	return false
}

func decodeOptionalJSON(r *http.Request, v any) bool {
	if r.Body == nil {
		return false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		return false
	}
	return json.Unmarshal(body, v) == nil
}
