package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/connlimit"
	"9router/proxy/internal/handlerutil"
)

// HandleReorderConnection handles POST /api/connections/{id}/reorder.
// Body: {"direction": "up"|"down"}.
//
// The whole swap plus the 1..N renumbering happens in one SQLite transaction,
// so the pool can never end up with two rows sharing a priority. See
// Repo.ReorderProviderConnections for why the previous two-PUT client swap was
// not safe.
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
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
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
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "connections": conns})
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
func (h *DashboardHandler) HandleExportProviderKeys(w http.ResponseWriter, r *http.Request) {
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

// HandleDeleteConnection handles DELETE /api/connections/{id}.
// Calls DeleteProviderConnectionWithCount and prunes combos when the last
// connection for a non-keyless provider is removed.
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
