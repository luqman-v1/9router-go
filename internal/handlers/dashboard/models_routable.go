package dashboard

import (
	"net/http"
	"strings"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
)

// HandleGetRoutableModels handles GET /api/models/routable.
//
// It answers with the ids GET /v1/models?connected=1 publishes - combos plus
// models of providers that can serve right now - so the CLI tool config form
// suggests ids the gateway can actually route instead of the whole catalog.
func (h *DashboardHandler) HandleGetRoutableModels(w http.ResponseWriter, r *http.Request) {
	ch := h.ChatH
	if ch == nil {
		ch = chat.NewChatHandler(h.Repo)
	}
	result := ch.BuildModelsListResult(r.Context(), chat.ListModeConnected)
	ids := make([]string, 0, len(result.Models))
	for _, m := range result.Models {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"models": ids})
}

// HandleCheckModelRoute handles GET /api/models/route-check?id=<model>.
//
// Advisory pre-flight verdict for the CLI tool config form: does dispatch have
// a provider that can serve this model id right now, and if not, why.
func (h *DashboardHandler) HandleCheckModelRoute(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing id query parameter")
		return
	}
	ch := h.ChatH
	if ch == nil {
		ch = chat.NewChatHandler(h.Repo)
	}
	handlerutil.WriteJSON(w, http.StatusOK, ch.CheckModelRoute(r.Context(), id))
}
