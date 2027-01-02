package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"github.com/samber/lo"

	"9router/proxy/internal/connlimit"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// reorderConnRef is the only connection shape the reorder endpoint returns:
// the swap result needs ids and ranks, never the stored credential blob in
// Data (GHSA-56m7-5v55-3p4r).
type reorderConnRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Priority *int   `json:"priority,omitempty"`
}

func reorderRefs(conns []*models.ProviderConnection) []reorderConnRef {
	return lo.Map(conns, func(c *models.ProviderConnection, _ int) reorderConnRef {
		return reorderConnRef{ID: c.ID, Provider: c.Provider, Priority: c.Priority}
	})
}

func (h *DashboardHandler) HandleReorderConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var body struct {
		Direction string `json:"direction"`
		TargetID  string `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	// The status-tab chevrons name the visible neighbour explicitly: the pool's
	// own next row can be a hidden error/banned row the tab does not show
	// (#2905). A request with targetId swaps exactly those two rows; the
	// direction form stays as the fallback for callers that predate it.
	if targetID := strings.TrimSpace(body.TargetID); targetID != "" {
		conn, err := h.Repo.GetProviderConnectionByID(id)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if conn == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
			return
		}
		target, err := h.Repo.GetProviderConnectionByID(targetID)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if target == nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "target connection not found")
			return
		}
		if target.Provider != conn.Provider {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "target connection belongs to another provider")
			return
		}
		if err := h.Repo.ReorderProviderConnectionsBetween(conn.Provider, id, targetID); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		conns, err := h.Repo.GetProviderConnections(conn.Provider, false)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "connections": reorderRefs(conns)})
		return
	}

	direction := 0
	switch strings.ToLower(strings.TrimSpace(body.Direction)) {
	case "up":
		direction = -1
	case "down":
		direction = 1
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `direction must be "up" or "down"`)
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	if err := h.Repo.ReorderProviderConnections(conn.Provider, id, direction); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	conns, err := h.Repo.GetProviderConnections(conn.Provider, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "connections": reorderRefs(conns)})
}

func mergeMapField(target map[string]any, key string, source map[string]any) {
	existing, _ := target[key].(map[string]any)
	if existing == nil {
		existing = make(map[string]any)
	}
	for k, v := range source {
		existing[k] = v
	}
	target[key] = existing
}

// HandleExportProviderKeys handles GET /api/providers/{id}/export-keys.
// Returns all stored connections for a given provider with unmasked raw credentials.
// Matches upstream decolua/9router#4889 exportProviderKeys contract.
//
// The whole payload is raw provider credentials, so the caller has to be a
// dashboard credential (#2037): middleware.RequireDashboardAuth admits an
// engine client key — the credential handed to a client app — and that caller
// has no business reading the gateway's provider accounts. This is the same
// check GET /api/keys applies for its secret column, and it runs before the
// row read so an unprivileged caller never reaches the credentials.
func (h *DashboardHandler) HandleExportProviderKeys(w http.ResponseWriter, r *http.Request) {
	if !middleware.CallerIsDashboardPrivileged(h.Repo, r) {
		handlerutil.WriteJSONError(w, http.StatusForbidden,
			"Forbidden: dashboard credentials required to export raw provider keys")
		return
	}

	providerID := getURLParam(r, "id")
	if providerID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider ID required")
		return
	}

	conns, err := h.Repo.GetProviderConnections(providerID, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type exportedKey struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		AuthType string `json:"authType"`
		Key      string `json:"key"`
	}

	exported := make([]exportedKey, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &data)
		}
		key := ""
		if data != nil {
			if k, ok := data["apiKey"].(string); ok && k != "" {
				key = k
			} else if tok, ok := data["accessToken"].(string); ok && tok != "" {
				key = tok
			}
		}

		name := ""
		if c.Name != nil && *c.Name != "" {
			name = *c.Name
		} else if c.Email != nil && *c.Email != "" {
			name = *c.Email
		} else {
			name = c.ID
		}

		exported = append(exported, exportedKey{
			ID:       c.ID,
			Name:     name,
			AuthType: c.AuthType,
			Key:      key,
		})
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connections": exported,
	})
}

func (h *DashboardHandler) HandleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	provider, remaining, err := h.Repo.DeleteProviderConnectionWithCount(r.Context(), id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	connlimit.Close(id) // release breaker/backoff state so nothing leaks
	liveModelsCatalog.invalidate(id)
	if provider != "" && remaining == 0 {
		h.pruneDeletedProviderFromCombosBestEffort(r.Context(), provider)
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}
