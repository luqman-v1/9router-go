package dashboard

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

func (h *DashboardHandler) HandleListJailbreakModels(w http.ResponseWriter, r *http.Request) {
	configs, err := h.Repo.ListJailbreakModelConfigs()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, configs)
}

func (h *DashboardHandler) HandleSetJailbreakModel(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The id travels in the body rather than the path on purpose: model ids
	// contain "/" and ":" ("tkh/mimo-v2.6-flash:free"), and chi hands back the
	// still-encoded segment for those, so a path parameter silently stored a key
	// that never matched the real id again — the toggle looked on, then came
	// back off after a reload.
	var req struct {
		ID       string `json:"id"`
		Enabled  *bool  `json:"enabled"`
		PresetID string `json:"presetId"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ID == "" || len(req.ID) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	enabled := false
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else if req.PresetID != "" {
		enabled = req.PresetID != "off" && req.PresetID != "none"
	}
	presetID := req.PresetID
	if enabled && (presetID == "" || presetID == "on") {
		presetID = "default"
	}
	if err := h.Repo.SetJailbreakModelPreset(req.ID, presetID, enabled); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"id":       req.ID,
		"enabled":  enabled,
		"presetId": presetID,
	})
}

// HandleSetJailbreakKeyModel arms a preset for one model under one API key.
// The binding outranks the same model's global binding on the request path,
// so a resold client gets a different persona than the operator's own key.
func (h *DashboardHandler) HandleSetJailbreakKeyModel(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		KeyID    string `json:"keyId"`
		ID       string `json:"id"`
		Enabled  *bool  `json:"enabled"`
		PresetID string `json:"presetId"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.KeyID == "" || len(req.KeyID) > 100 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid api key id")
		return
	}
	if req.ID == "" || len(req.ID) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	enabled := false
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else if req.PresetID != "" {
		enabled = req.PresetID != "off" && req.PresetID != "none"
	}
	presetID := req.PresetID
	if enabled && (presetID == "" || presetID == "on") {
		presetID = "default"
	}
	if err := h.Repo.SetJailbreakKeyModelPreset(req.KeyID, req.ID, presetID, enabled); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "keyId": req.KeyID, "id": req.ID,
		"enabled": enabled, "presetId": presetID,
	})
}

// HandleDeleteJailbreakKeyModel removes one key-scoped binding outright.
// Turning a binding off is a stored state the operator toggles back; this is
// the only path that drops the row, which is what the dashboard's per-key
// delete button calls. The same model's global binding is left untouched.
func (h *DashboardHandler) HandleDeleteJailbreakKeyModel(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		KeyID string `json:"keyId"`
		ID    string `json:"id"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.KeyID == "" || len(req.KeyID) > 100 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid api key id")
		return
	}
	if strings.TrimSpace(req.ID) == "" || len(req.ID) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	if err := h.Repo.DeleteJailbreakKeyModel(req.KeyID, req.ID); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "keyId": req.KeyID, "id": req.ID})
}

// HandleListJailbreakKeyBindings returns the key-scoped bindings for one API
// key, already filtered to that key. The map is keyed by the bare model id.
func (h *DashboardHandler) HandleListJailbreakKeyBindings(w http.ResponseWriter, r *http.Request) {
	keyID := r.URL.Query().Get("keyId")
	if keyID == "" || len(keyID) > 100 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid api key id")
		return
	}
	configs, err := h.Repo.ListJailbreakModelConfigs()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]db.JailbreakModelConfig{}
	for k, cfg := range configs {
		if cfg.APIKeyID != keyID {
			continue
		}
		out[strings.TrimPrefix(k, keyID+":")] = cfg
	}
	handlerutil.WriteJSON(w, http.StatusOK, out)
}
