package dashboard

import (
	"net/http"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
)

// HandleGetModelInventory handles GET /api/models/inventory.
//
// It answers the Models page with every model the gateway can publish on
// /v1/models and whether the operator has switched it off, grouped by
// provider. The set is built by the chat handler that owns the listing, so the
// page cannot drift from what the endpoint actually serves.
func (h *DashboardHandler) HandleGetModelInventory(w http.ResponseWriter, r *http.Request) {
	ch := h.ChatH
	if ch == nil {
		// A handler built outside a boot (tests, tooling) still has a repo, and
		// the inventory is a read-only view of it.
		ch = chat.NewChatHandler(h.Repo)
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"providers": ch.ModelInventory(),
	})
}
