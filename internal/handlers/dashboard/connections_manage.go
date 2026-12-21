package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/connlimit"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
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
		// targetID, when set, swaps the connection with that specific peer
		// instead of the full-pool neighbour on the given direction. The
		// dashboard passes the visible tab neighbour so a chevron on the
		// Active tab never swaps past a hidden error/banned row.
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	direction := 0
	rawDirection := strings.ToLower(strings.TrimSpace(body.Direction))
	switch rawDirection {
	case "up":
		direction = -1
	case "down":
		direction = 1
	case "":
		// Directionless call: only valid when the caller named the peer to
		// swap with (targetId), which is how the dashboard swaps inside a
		// filtered status tab.
		if body.TargetID == "" {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, `direction must be "up" or "down"`)
			return
		}
	default:
		// An explicit direction must always be "up" or "down"; a garbage
		// direction is a client error regardless of whether targetId is set.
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

	var reorderErr error
	if body.TargetID != "" {
		reorderErr = h.Repo.ReorderProviderConnectionsBetween(r.Context(), conn.Provider, id, body.TargetID)
	} else {
		reorderErr = h.Repo.ReorderProviderConnections(conn.Provider, id, direction)
	}
	if reorderErr != nil {
		// Report reorderErr, not err: err is nil here (it was reassigned by
		// the successful lookup above), so err.Error() would panic.
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, reorderErr.Error())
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
