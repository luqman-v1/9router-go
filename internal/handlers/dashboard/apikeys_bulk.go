package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/keikey"
)

// maxBulkDeleteIDs is the per-request cap, taken from the Pro source
// (giienew/9router-pro v0.5.109-pro.32, MAX_BULK_IMPORT_ITEMS): the same 50 the
// bulk imports and the bulk key editor use. Operator-facing behaviour from Pro,
// not an upstream-parity claim.
const maxBulkDeleteIDs = 50

// keyFailure is one id the batch refused, with the reason the dashboard shows
// next to it.
type keyFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// HandleBulkDeleteApiKeys handles DELETE /api/keys/bulk (issue #2659, from the
// Pro source). The body is {ids: [...]}; the answer is per-key — successes in
// `deleted`, failures in `failed` — so one bad id never aborts the rest, and an
// operator deleting N keys learns exactly which ones landed instead of a bare
// ok that hid half the batch.
func (h *DashboardHandler) HandleBulkDeleteApiKeys(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
			return
		}
		defer func() { _ = r.Body.Close() }()
		if len(body) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
		}
	}
	if len(req.IDs) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "ids[] is required")
		return
	}
	if len(req.IDs) > maxBulkDeleteIDs {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"Bulk delete is limited to 50 keys per request")
		return
	}

	deleted := make([]string, 0, len(req.IDs))
	failed := make([]keyFailure, 0)
	for _, id := range req.IDs {
		// Existence is checked before the delete because the store's DELETE is
		// a no-op on a missing row: without the check a typo'd id would be
		// answered with success and the operator would never learn it. A store
		// failure is per-key too — one unreadable row must not abort the rest.
		existing, err := h.Repo.GetApiKeyByID(id)
		if err != nil {
			failed = append(failed, keyFailure{ID: id, Error: err.Error()})
			continue
		}
		if existing == nil {
			failed = append(failed, keyFailure{ID: id, Error: "Key not found"})
			continue
		}
		if err := h.Repo.DeleteApiKey(id); err != nil {
			failed = append(failed, keyFailure{ID: id, Error: err.Error()})
			continue
		}
		// Same cache hygiene as the single-key path: the cached row would keep
		// the deleted key authenticating until its TTL.
		keikey.DefaultAuthCache().InvalidateByID(id)
		deleted = append(deleted, id)
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "failed": failed})
}
