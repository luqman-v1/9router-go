package dashboard

import (
	"net/http"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
)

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
