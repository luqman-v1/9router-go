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

var intelligenceCategories = map[string]bool{
	"coding": true, "review": true, "planning": true, "analysis": true,
	"debugging": true, "documentation": true, "default": true,
}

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
