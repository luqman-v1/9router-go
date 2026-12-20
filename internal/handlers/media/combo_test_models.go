package media

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/handlerutil"
)

type comboTestModelsRequest struct {
	Models []string `json:"models"`
	Kind   string   `json:"kind"`
}

type comboModelTestItem struct {
	Model     string `json:"model"`
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
	Status    int    `json:"status,omitempty"`
}

type comboTestSummary struct {
	Total int `json:"total"`
	Alive int `json:"alive"`
	Dead  int `json:"dead"`
}

type comboTestModelsResponse struct {
	ComboID string               `json:"comboId"`
	Summary comboTestSummary     `json:"summary"`
	Results []comboModelTestItem `json:"results"`
}

// HandleComboTestModels handles POST /api/combos/{id}/test-models.
// Probes models in a combo sequentially to avoid socket exhaustion.
// Supports both persisted combos and draft combos.
// Port of upstream open-sse / Next.js PR #5246.
func (h *MediaHandler) HandleComboTestModels(w http.ResponseWriter, r *http.Request) {
	comboID := chi.URLParam(r, "id")
	if comboID == "" {
		comboID = strings.TrimPrefix(r.URL.Path, "/api/combos/")
		comboID = strings.TrimSuffix(comboID, "/test-models")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req comboTestModelsRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &req)
	}

	kind := req.Kind
	if kind == "" {
		kind = "llm"
	}
	// An explicit kind in the request is the caller naming the lane it wants
	// probed; the stored combo kind is only a default, so it must not override
	// it. The dashboard's embedding pages send kind=embedding for a combo whose
	// stored kind is "llm", and losing that spelling probed chat against an
	// embedding model — a 400 that reads as "0/2 Alive" for a perfectly healthy
	// combo.
	explicitKind := req.Kind != ""

	models := req.Models
	if len(models) == 0 && comboID != "" && comboID != "draft" {
		if h.Repo == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Combo not found")
			return
		}
		combo, err := h.Repo.GetComboById(comboID)
		if err != nil || combo == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Combo not found")
			return
		}
		if combo.Models != "" {
			_ = json.Unmarshal([]byte(combo.Models), &models)
		}
		if !explicitKind && combo.Kind != nil && *combo.Kind != "" {
			kind = *combo.Kind
		}
	}

	if len(models) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "No models in combo to test")
		return
	}

	results := make([]comboModelTestItem, 0, len(models))
	for _, m := range models {
		cleanModel := strings.TrimSpace(m)
		if cleanModel == "" {
			continue
		}
		probeRes := h.probeModel(r, cleanModel, kind)
		// A combo can be stored as "llm" while its seats serve only embeddings:
		// that kind is also what keeps the card visible under Combo and Routing,
		// so embedding combos are commonly saved that way. When the chat probe
		// comes back saying the model is an embedding model, probe the lane it
		// actually serves instead of reporting a healthy seat dead.
		if !probeRes.OK && kind != "embedding" && isEmbeddingOnlyError(probeRes.Error) {
			if alt := h.probeModel(r, cleanModel, "embedding"); alt.OK {
				probeRes = alt
			}
		}
		item := comboModelTestItem{
			Model:     cleanModel,
			OK:        probeRes.OK,
			LatencyMs: probeRes.LatencyMs,
			Error:     probeRes.Error,
			Status:    probeRes.Status,
		}
		results = append(results, item)
	}

	alive := 0
	for _, res := range results {
		if res.OK {
			alive++
		}
	}
	dead := len(results) - alive

	resp := comboTestModelsResponse{
		ComboID: comboID,
		Summary: comboTestSummary{
			Total: len(results),
			Alive: alive,
			Dead:  dead,
		},
		Results: results,
	}

	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// isEmbeddingOnlyError reports whether an upstream refused a chat probe because
// the model serves embeddings only. Providers word it differently ("… is an
// embedding model and cannot be used with the chat/completions endpoint",
// "This model supports embeddings, not chat completions", Google's "… is not
// found for API version v1main, or is not supported for generateContent"), so
// match the phrases instead of the status code: a bare 400 for an unknown model
// must stay dead.
func isEmbeddingOnlyError(msg string) bool {
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	for _, marker := range []string{
		"is an embedding model",
		"supports embeddings",
		"use the /embeddings endpoint",
		"not supported for generatecontent",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
