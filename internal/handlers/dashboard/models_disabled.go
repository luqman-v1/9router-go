package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/modelhealth"
)

func extractModelInfoFromCustomRow(key, value string) (provider string, modelID string) {
	parts := strings.Split(key, "|")
	if len(parts) >= 2 {
		provider = parts[0]
		modelID = parts[1]
		return
	}
	if value != "" {
		var cm db.CustomModel
		if err := json.Unmarshal([]byte(value), &cm); err == nil {
			provider = cm.ProviderAlias
			modelID = cm.ID
			return
		}
	}
	modelID = key
	return
}

func (h *DashboardHandler) appendDisabledModels(provider string, modelIDs []string) {
	if provider == "" || len(modelIDs) == 0 || h.Repo == nil {
		return
	}
	existing := []string{}
	seen := make(map[string]bool)
	if raw, err := h.Repo.GetKV("disabledModels", provider); err == nil && raw != "" {
		if err := json.Unmarshal([]byte(raw), &existing); err == nil {
			for _, id := range existing {
				seen[id] = true
			}
		}
	}
	added := false
	for _, id := range modelIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			existing = append(existing, trimmed)
			added = true
		}
	}
	if added {
		if b, err := json.Marshal(existing); err == nil {
			_ = h.Repo.SetKV("disabledModels", provider, string(b))
		}
	}
}

// customModelBelongsToProvider decides whether one kv customModels row belongs to
// a provider node.
//
// The key is not always a discriminator: the import path writes
// "<providerAlias>|<id>|<type>" while the single-model form can write a bare id,
// so the key's first segment is checked first and the stored providerAlias field
// is the fallback. A row that matches neither is left alone rather than guessed
// at — removing another provider's models is not recoverable from here.
func customModelBelongsToProvider(key, value, provider string) bool {
	if alias, _, ok := strings.Cut(key, "|"); ok && alias == provider {
		return true
	}
	var cm db.CustomModel
	if err := json.Unmarshal([]byte(value), &cm); err != nil {
		return false
	}
	return cm.ProviderAlias == provider
}

// HandleGetDisabledModels handles GET /api/models/disabled.
// Returns disabled models per provider from kv scope disabledModels.
func (h *DashboardHandler) HandleGetDisabledModels(w http.ResponseWriter, r *http.Request) {
	kv, err := h.Repo.GetKVScope("disabledModels")
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	result := make(map[string]any, len(kv))
	for k, v := range kv {
		var arr any
		if err := json.Unmarshal([]byte(v), &arr); err == nil {
			result[k] = arr
		} else {
			result[k] = v
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, result)
}

// HandleSaveDisabledModels handles PUT /api/models/disabled/{provider}.
// Saves an array of disabled model IDs for a provider in kv scope disabledModels.
func (h *DashboardHandler) HandleSaveDisabledModels(w http.ResponseWriter, r *http.Request) {
	provider := getURLParam(r, "provider")
	if unescaped, err := url.PathUnescape(provider); err == nil && unescaped != "" {
		provider = unescaped
	}
	if provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	var modelsArr any
	switch v := raw.(type) {
	case []any:
		modelsArr = v
	case map[string]any:
		if m, ok := v["models"]; ok {
			modelsArr = m
		} else if dm, ok := v["disabledModels"]; ok {
			modelsArr = dm
		} else {
			modelsArr = []any{}
		}
	default:
		modelsArr = []any{}
	}

	b, err := json.Marshal(modelsArr)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal models")
		return
	}

	// What the operator is changing, model by model. The write is a whole-list
	// PUT, so the diff against what is stored is the only record of which
	// models the operator actually touched — and that diff is what decides
	// whether a model becomes the operator's or the scheduler's.
	next := modelIDSet(modelsArr)
	prev := storedDisabledModels(h.Repo, provider)

	if err := h.Repo.SetKV("disabledModels", provider, string(b)); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Combos are not model-health candidates and are not provider seats, so
	// their bucket must not feed the per-model breaker or the smart-combo
	// reconciler. The row is written above either way.
	if provider != chat.CombosModelBucket {
		h.recordDisabledModelActions(provider, prev, next)
		// A model the operator switched off leaves every combo it was in, and
		// one they switch back on is picked up again by the rule that owns it.
		h.reconcileSmartCombosBestEffort(r.Context(), "models disabled")
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"provider":       provider,
		"disabledModels": modelsArr,
	})
}

// recordDisabledModelActions reports the operator's own enable/disable
// decisions to the model-health loop.
//
// The disabled-models write is a whole-list PUT, so the only record of what the
// operator actually decided is the diff against what was stored. Without this
// the loop never learns that a model became the operator's: a model the
// operator re-enables stays marked scheduler-owned, so the loop refuses to
// disable it again after fresh failures, and with auto-enable on it silently
// re-enables a model the operator switched off by hand. Both are the exact
// cases the panel promises not to do.
//
// The loop is looked up per request rather than captured at construction: the
// router is built before the app's OnStart hook starts the scheduler, so a
// handler that snapshotted the loop at construction would hold nil in
// production and record nothing — which is exactly the bug this fixes.
//
// A loop that is not published (tests, tooling) is a no-op rather than an
// error: the disabled list itself has already been written and answered.
func (h *DashboardHandler) recordDisabledModelActions(provider string, prev, next map[string]bool) {
	loop := h.ModelHealth
	if loop == nil {
		loop = modelhealth.ActiveLoop()
	}
	if loop == nil {
		return
	}
	for id := range next {
		if !prev[id] {
			loop.RecordOperatorAction(
				modelhealth.Candidate{Provider: provider, Model: id},
				modelhealth.ActionDisabled, "operator disabled the model",
			)
		}
	}
	for id := range prev {
		if !next[id] {
			loop.RecordOperatorAction(
				modelhealth.Candidate{Provider: provider, Model: id},
				modelhealth.ActionEnabled, "operator re-enabled the model",
			)
		}
	}
}

// storedDisabledModels reads the provider's currently stored disabled list.
// A read that fails reads as empty: the diff then reports every newly disabled
// model, which is the safe direction — recording an action the operator did
// take is harmless, while missing one leaves the scheduler mark in place.
func storedDisabledModels(repo *db.Repo, provider string) map[string]bool {
	kv, err := repo.GetKVScope("disabledModels")
	if err != nil {
		return map[string]bool{}
	}
	raw, ok := kv[provider]
	if !ok {
		return map[string]bool{}
	}
	var arr []string
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(arr))
	for _, id := range arr {
		out[id] = true
	}
	return out
}

// modelIDSet reduces a decoded request body's model list to a set. The body
// may arrive as an array or wrapped in an object, so both shapes are read.
func modelIDSet(v any) map[string]bool {
	out := map[string]bool{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out[s] = true
		}
	}
	return out
}

// HandleGetModelAliases handles GET /api/models/alias.
func (h *DashboardHandler) HandleGetModelAliases(w http.ResponseWriter, r *http.Request) {
	aliases, err := h.Repo.GetModelAliases()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res := make(map[string]string, len(aliases))
	for k, v := range aliases {
		res[string(k)] = v
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"aliases": res})
}

// HandleSetModelAlias handles PUT /api/models/alias.
func (h *DashboardHandler) HandleSetModelAlias(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Model string `json:"model"`
		Alias string `json:"alias"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Model == "" || req.Alias == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "model and alias required")
		return
	}

	if h.guardNameCollision(w, nsModelAlias, req.Alias) {
		return
	}

	valBytes, _ := json.Marshal(req.Model)
	if err := h.Repo.SetKV("modelAliases", req.Alias, string(valBytes)); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true, "model": req.Model, "alias": req.Alias})
}

// HandleDeleteModelAlias handles DELETE /api/models/alias.
func (h *DashboardHandler) HandleDeleteModelAlias(w http.ResponseWriter, r *http.Request) {
	alias := r.URL.Query().Get("alias")
	if alias == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "alias required")
		return
	}
	if err := h.Repo.DeleteKV("modelAliases", alias); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}
