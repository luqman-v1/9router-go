package dashboard

import (
	"errors"
	"io"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// Variants: one prompt attached to a custom name backed by exactly one
// provider/model. The name answers through a generated single-member combo of
// the same name, so a request for the variant injects its prompt while the raw
// model id never does. There is no UI: these are the API surface the issue
// specifies, and the dashboard keeps the Svelte combos and prompt screens it
// already has.

// HandleCreateVariant handles POST /api/variants.
func (h *DashboardHandler) HandleCreateVariant(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Name   string `json:"name"`
		Model  string `json:"model"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing variant name")
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing variant prompt")
		return
	}
	// The variant name is addressed bare, so it takes the same collision
	// guards a combo name takes: no shadowing alias, no occupied combo name.
	if h.guardNameCollision(w, nsCombo, name) {
		return
	}
	if existing, err := h.Repo.GetVariant(r.Context(), name); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	} else if existing != nil {
		writeNameConflict(w, "VARIANT_NAME_CONFLICT", name,
			"a variant named \""+name+"\" already exists; rename it or delete it first")
		return
	}

	if err := h.Repo.CreateVariant(r.Context(), name, strings.TrimSpace(req.Model), req.Prompt); err != nil {
		if errors.Is(err, db.ErrVariantExists) {
			writeNameConflict(w, "VARIANT_NAME_CONFLICT", name,
				"a variant named \""+name+"\" already exists; rename it or delete it first")
			return
		}
		// The remaining failures are shape problems: an empty or
		// combo-named backing, an unknown provider.
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": name})
}

// HandleUpdateVariant handles PUT /api/variants/{name}. Every field is
// optional: a rename moves the name (and the combo it answers to), a new
// backing rewrites the combo's single member, a new prompt replaces the
// injected text. The combo stays in sync inside the same transaction.
func (h *DashboardHandler) HandleUpdateVariant(w http.ResponseWriter, r *http.Request) {
	current := strings.TrimSpace(getURLParam(r, "name"))
	if current == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing variant name")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Name   string `json:"name"`
		Model  string `json:"model"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	newName := strings.TrimSpace(req.Name)
	if newName != "" && newName != current {
		if h.guardNameCollision(w, nsCombo, newName) {
			return
		}
		if existing, err := h.Repo.GetVariant(r.Context(), newName); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		} else if existing != nil {
			writeNameConflict(w, "VARIANT_NAME_CONFLICT", newName,
				"a variant named \""+newName+"\" already exists; rename that one first")
			return
		}
	}

	err = h.Repo.UpdateVariant(r.Context(), current, req.Name, strings.TrimSpace(req.Model), req.Prompt)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrVariantExists):
			writeNameConflict(w, "VARIANT_NAME_CONFLICT", newName,
				"a variant named \""+newName+"\" already exists; rename that one first")
		case errors.Is(err, db.ErrVariantNotFound):
			handlerutil.WriteJSONError(w, http.StatusNotFound, err.Error())
		default:
			handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	if newName == "" {
		newName = current
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": newName})
}

// HandleDeleteVariant handles DELETE /api/variants/{name}. The generated
// combo goes with it.
func (h *DashboardHandler) HandleDeleteVariant(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(getURLParam(r, "name"))
	if name == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing variant name")
		return
	}
	existing, err := h.Repo.GetVariant(r.Context(), name)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "variant not found")
		return
	}
	if err := h.Repo.DeleteVariant(r.Context(), name); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": name})
}
