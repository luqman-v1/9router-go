package handlers

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/translator"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// detailListItem is one collapsed Details-tab row.
type detailListItem struct {
	ID           string           `json:"id"`
	Timestamp    string           `json:"timestamp"`
	Provider     string           `json:"provider"`
	Model        string           `json:"model"`
	ConnectionID string           `json:"connectionId,omitempty"`
	Status       string           `json:"status"`
	Latency      map[string]int64 `json:"latency"`
	Tokens       map[string]any   `json:"tokens"`
	Account      string           `json:"account,omitempty"`
	Cost         float64          `json:"cost,omitempty"`
	Combo        string           `json:"combo,omitempty"`
	Protocol     string           `json:"protocol,omitempty"`
	LoopWarning  string           `json:"loopWarning,omitempty"`
}

// HandleRequestDetails returns paged request detail objects for the Details tab.
//
// Only the values the table renders travel in the list. The request messages and
// response body stay in the database until /api/usage/request-detail/{id} is
// called for the row a user opens, which turns a 400 KB page into a 4 KB one.
func HandleRequestDetails(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit := 50
		offset := 0
		if lStr := r.URL.Query().Get("limit"); lStr != "" {
			if parsed, err := strconv.Atoi(lStr); err == nil && parsed > 0 && parsed <= 100 {
				limit = parsed
			}
		}
		if oStr := r.URL.Query().Get("offset"); oStr != "" {
			if parsed, err := strconv.Atoi(oStr); err == nil && parsed >= 0 {
				offset = parsed
			}
		}

		rows, total, err := repo.GetRequestDetailsPaged(r.Context(), limit, offset, detailsSince(r.URL.Query().Get("period"), time.Now()))
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}

		details := make([]detailListItem, 0, len(rows))
		for _, row := range rows {
			details = append(details, newDetailListItem(row))
		}

		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"details": details,
			"total":   total,
			"limit":   limit,
			"offset":  offset,
		})
	}
}

// detailsSince turns ?period into the timestamp floor for the request-details
// table. An empty result means unbounded: an absent parameter and `all` read the
// whole table, while `today`, `24h`, `<n>h` and `<n>d` each start where
// resolveUsagePeriod says — the same resolver /api/usage/stats uses, so the two
// sections cannot disagree about what "last 7 days" means.
func detailsSince(raw string, now time.Time) string {
	if raw == "" || raw == "all" {
		return ""
	}
	window := resolveUsagePeriod(raw, now)
	if !window.since.IsZero() {
		return window.since.UTC().Format(time.RFC3339)
	}
	if window.days > 0 {
		return now.AddDate(0, 0, -window.days).UTC().Format(time.RFC3339)
	}
	return ""
}

// newDetailListItem maps a collapsed row onto the wire shape, running the same
// cached_tokens normalization the full-payload path applied, so a row reads the
// same before and after the collapse.
func newDetailListItem(row db.RequestDetailListRow) detailListItem {
	tokens := map[string]any{}
	if row.TokensJSON != "" {
		if err := json.Unmarshal([]byte(row.TokensJSON), &tokens); err != nil {
			tokens = map[string]any{}
		}
	}
	if rawTokens, err := json.Marshal(tokens); err == nil {
		tokens["cached_tokens"] = float64(translator.CachedTokensFromJSON(rawTokens))
	}
	account := row.Account
	if account == "" {
		if row.ConnectionID != "" {
			account = row.ConnectionID
		} else {
			account = "Default"
		}
	}
	protocol := row.Protocol
	if protocol == "" {
		protocol = "OpenAI-Chat"
	}
	return detailListItem{
		ID:           row.ID,
		Timestamp:    row.Timestamp,
		Provider:     row.Provider,
		Model:        row.Model,
		ConnectionID: row.ConnectionID,
		Status:       row.Status,
		Latency:      map[string]int64{"ttft": row.LatencyTTFT, "total": row.LatencyTotal},
		Tokens:       tokens,
		Account:      account,
		Cost:         row.Cost,
		Combo:        row.Combo,
		Protocol:     protocol,
		LoopWarning:  row.LoopWarning,
	}
}

// HandleRequestDetail serves the full stored payload for one request: the
// request messages and the response body the list deliberately omits.
func HandleRequestDetail(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// chi keys a request id by the raw path segment, so a model id that
		// contains a "/" arrives still percent-encoded ("<millis>-<model>" is
		// the requestDetails primary key, and slashed custom model ids are
		// valid since #584). Unescape before the repository read, or the
		// lookup misses a row that exists and the payload modal breaks for
		// every such request.
		id, err := url.PathUnescape(r.PathValue("id"))
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request id")
			return
		}
		raw, err := repo.GetRequestDetailByID(id)
		if err != nil {
			// A detail that was never recorded, or has since been pruned by
			// retention, is a 404 rather than a server fault.
			if errors.Is(err, sql.ErrNoRows) {
				handlerutil.WriteJSONError(w, http.StatusNotFound, "request detail not found")
				return
			}
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}

		var item map[string]any
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "stored request detail is unreadable")
			return
		}
		if tokens, ok := item["tokens"].(map[string]any); ok {
			if rawTokens, marshalErr := json.Marshal(tokens); marshalErr == nil {
				tokens["cached_tokens"] = float64(translator.CachedTokensFromJSON(rawTokens))
			}
		}

		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"detail": item})
	}
}
