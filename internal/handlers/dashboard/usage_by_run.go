package dashboard

import (
	"net/http"

	"9router/proxy/internal/handlerutil"
)

// Per-run cost rows (issue #2712, OmniRoute src/app/api/usage/by-run/route.ts):
// the read side of the client run tags. The rows are written by the usage
// bundle's transaction; this file only lists them.

// maxRunIDLen is the by-run query's run_id ceiling (OmniRoute's contract:
// required, 1-256 characters, else 400).
const maxRunIDLen = 256

// HandleUsageByRun handles GET /api/usage/by-run?run_id=<id>: the exact
// per-call cost rows every request tagged with that run id spent, newest
// first. The match is exact — no wildcard; a caller following the
// <lane>/<run-id> convention can pass the bare lane string to get the rows
// tagged with the lane itself.
func (h *DashboardHandler) HandleUsageByRun(w http.ResponseWriter, r *http.Request) {
	runID := r.URL.Query().Get("run_id")
	if runID == "" || len(runID) > maxRunIDLen {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "run_id is required and must be 1-256 characters")
		return
	}

	rows, err := h.Repo.GetUsageByRunTag(runID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	out := make([]usageByRunEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, usageByRunEntry{
			Provider:            row.Provider,
			Model:               row.Model,
			TokensInput:         row.TokensInput,
			TokensOutput:        row.TokensOutput,
			TokensCacheRead:     row.TokensCacheRead,
			TokensCacheCreation: row.TokensCacheCreation,
			TokensReasoning:     row.TokensReasoning,
			AmountUSD:           row.AmountUSD,
			RequestID:           row.RequestID,
			Timestamp:           row.Timestamp,
		})
	}
	handlerutil.WriteJSON(w, http.StatusOK, out)
}

// usageByRunEntry is one element of the by-run response; the field names are
// the OmniRoute contract's snake_case wire shape.
type usageByRunEntry struct {
	Provider            string  `json:"provider"`
	Model               string  `json:"model"`
	TokensInput         int     `json:"tokens_input"`
	TokensOutput        int     `json:"tokens_output"`
	TokensCacheRead     int     `json:"tokens_cache_read"`
	TokensCacheCreation int     `json:"tokens_cache_creation"`
	TokensReasoning     int     `json:"tokens_reasoning"`
	AmountUSD           float64 `json:"amount_usd"`
	RequestID           string  `json:"request_id"`
	Timestamp           string  `json:"timestamp"`
}
