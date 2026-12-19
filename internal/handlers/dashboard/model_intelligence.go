package dashboard

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/modelintel"
)

// Model intelligence endpoints (issue #2678, port of OmniRoute
// src/app/api/intelligence/sync/route.ts + overrides/route.ts): the manual
// sync trigger, the status/health read, the per-source clear, and the user
// override CRUD. Mounted under the dashboard auth gate in BOTH route tables
// (dashboard.RegisterRoutes is mounted by tests only).

// intelligenceCategories is the closed set a stored category may name
// (OmniRoute's validation set). External input is validated here, at the
// boundary; reads treat the category as a plain string.
var intelligenceCategories = map[string]bool{
	"coding": true, "review": true, "planning": true, "analysis": true,
	"debugging": true, "documentation": true, "default": true,
}

// HandleGetIntelligenceSync reports the sync subsystem's status and
// per-source health. GET /api/intelligence/sync.
func (h *DashboardHandler) HandleGetIntelligenceSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	enabled := modelintel.Enabled()
	intervalMs := modelintel.SyncIntervalMs()
	status := map[string]any{
		"enabled":    enabled,
		"intervalMs": intervalMs,
		"sources":    []string{modelintel.Source},
	}
	sourcesDetail, err := h.Repo.GetIntelligenceSourcesHealth(ctx)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if latest, err := h.Repo.GetLatestIntelligenceSync(ctx, modelintel.Source); err == nil && latest != "" {
		status["lastSync"] = latest
		// nextSync is derived, not timer state: lastSync + the interval.
		if at, perr := time.Parse(time.RFC3339Nano, latest); perr == nil {
			status["nextSync"] = at.Add(time.Duration(intervalMs) * time.Millisecond).UTC().Format(time.RFC3339)
		}
		if health, ok := sourcesDetail[modelintel.Source]; ok {
			status["modelCount"] = health.Count
		}
	}
	if lastError, err := h.Repo.GetKV("model_intelligence", "lastError"); err == nil && lastError != "" {
		status["lastError"] = lastError
	}
	status["sourcesDetail"] = sourcesDetail
	handlerutil.WriteJSON(w, http.StatusOK, status)
}

// HandlePostIntelligenceSync triggers one sync pass. POST
// /api/intelligence/sync with an optional {"dryRun":true} body. A failed
// fetch answers 502 with the error (OmniRoute's contract); a dry run
// previews the row count without writing.
func (h *DashboardHandler) HandlePostIntelligenceSync(w http.ResponseWriter, r *http.Request) {
	dryRun := false
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err == nil && len(strings.TrimSpace(string(body))) > 0 {
		var req struct {
			DryRun bool `json:"dryRun"`
		}
		if json.Unmarshal(body, &req) == nil {
			dryRun = req.DryRun
		}
	}
	result := modelintel.Sync(r.Context(), h.Repo, dryRun)
	if !result.Success {
		handlerutil.WriteJSON(w, http.StatusBadGateway, result)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, result)
}

// HandleDeleteIntelligenceSync clears every synced arena_elo row. DELETE
// /api/intelligence/sync. Overrides are never touched.
func (h *DashboardHandler) HandleDeleteIntelligenceSync(w http.ResponseWriter, r *http.Request) {
	deleted, err := modelintel.ClearSynced(r.Context(), h.Repo)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"deleted": deleted,
		"message": "Synced intelligence data cleared",
	})
}

// HandleListIntelligenceOverrides lists the stored operator overrides.
// GET /api/intelligence/overrides. Additive over OmniRoute (which lists
// nowhere): the dashboard needs the rows to render the editor.
func (h *DashboardHandler) HandleListIntelligenceOverrides(w http.ResponseWriter, r *http.Request) {
	entries, err := h.Repo.ListIntelligence(r.Context(), db.IntelligenceSourceOverride, "")
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if entries == nil {
		entries = []db.ModelIntelligenceEntry{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": entries})
}

// HandleSetIntelligenceOverride writes one override row (the highest layer
// of the resolution order). POST /api/intelligence/overrides with
// {"model","category","score"}; score is clamped to [0,1].
func (h *DashboardHandler) HandleSetIntelligenceOverride(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var req struct {
		Model    string  `json:"model"`
		Category string  `json:"category"`
		Score    float64 `json:"score"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	model := strings.ToLower(strings.TrimSpace(req.Model))
	category := strings.ToLower(strings.TrimSpace(req.Category))
	if model == "" || category == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "model and category are required")
		return
	}
	if !intelligenceCategories[category] {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"category must be one of coding, review, planning, analysis, debugging, documentation, default")
		return
	}
	score := req.Score
	if score < 0 {
		score = 0
	} else if score > 1 {
		score = 1
	}
	if err := h.Repo.SetUserFitnessOverrideEntry(r.Context(), model, category, score); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"entry": map[string]any{
			"model":     model,
			"category":  category,
			"score":     score,
			"source":    db.IntelligenceSourceOverride,
			"expiresAt": nil,
		},
	})
}

// HandleDeleteIntelligenceOverride removes one override row, idempotently.
// DELETE /api/intelligence/overrides?model=&category= — the JSON body shape
// OmniRoute's route also accepts is honoured when the query is empty.
func (h *DashboardHandler) HandleDeleteIntelligenceOverride(w http.ResponseWriter, r *http.Request) {
	model := r.URL.Query().Get("model")
	category := r.URL.Query().Get("category")
	if model == "" || category == "" {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
		if err == nil && len(body) > 0 {
			var req struct {
				Model    string `json:"model"`
				Category string `json:"category"`
			}
			if json.Unmarshal(body, &req) == nil {
				if model == "" {
					model = req.Model
				}
				if category == "" {
					category = req.Category
				}
			}
		}
	}
	model = strings.ToLower(strings.TrimSpace(model))
	category = strings.ToLower(strings.TrimSpace(category))
	if model == "" || category == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "model and category are required (query param or JSON body)")
		return
	}
	deleted, err := h.Repo.DeleteUserFitnessOverrideEntry(r.Context(), model, category)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true, "deleted": deleted})
}
