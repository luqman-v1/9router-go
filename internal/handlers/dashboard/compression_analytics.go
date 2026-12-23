package dashboard

import (
	"net/http"
	"time"

	"9router/proxy/internal/analyticsrange"
	"9router/proxy/internal/handlerutil"
)

func (h *DashboardHandler) HandleGetCompressionAnalytics(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("period")
	if raw == "" {
		raw = r.URL.Query().Get("since")
	}
	win := analyticsrange.Resolve(raw, time.Now())

	summary, err := h.Repo.GetCompressionAnalyticsSummary(r.Context(), win)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The window the numbers describe, echoed so a client can tell an empty
	// window from one the server quietly answered for a different period.
	summary.Period = win.Label(raw)

	handlerutil.WriteJSON(w, http.StatusOK, summary)
}
