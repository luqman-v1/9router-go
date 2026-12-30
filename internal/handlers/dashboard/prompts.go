package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"regexp"

	"9router/proxy/internal/handlerutil"
)

// Dashboard CRUD for the prompt template library (issue #2706): the templates
// the chat lane expands through template://<slug>. A slug is validated here so
// a saved template is always addressable by the expansion's slug grammar.

// promptTemplateSlugRE is the slug grammar the chat-lane expansion matches.
var promptTemplateSlugRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// HandleGetPromptTemplates handles GET /api/prompts: one summary row per slug.
func (h *DashboardHandler) HandleGetPromptTemplates(w http.ResponseWriter, r *http.Request) {
	rows, err := h.Repo.ListPromptTemplates(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, rows)
}

// HandleSavePromptTemplate handles POST /api/prompts: a versioned save
// (identical content dedupes, changed content bumps the version).
func (h *DashboardHandler) HandleSavePromptTemplate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Slug        string   `json:"slug"`
		Content     string   `json:"content"`
		Variables   []string `json:"variables,omitempty"`
		Description *string  `json:"description,omitempty"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Slug == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing slug")
		return
	}
	if !promptTemplateSlugRE.MatchString(req.Slug) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"slug must match [A-Za-z0-9][A-Za-z0-9._-]* (it is addressed as template://<slug>)")
		return
	}
	if req.Content == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing content")
		return
	}
	row, err := h.Repo.SavePromptTemplate(r.Context(), req.Slug, req.Content, req.Variables, req.Description)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, row)
}

// HandleGetPromptTemplateVersions handles GET /api/prompts/{slug}: every
// retained version, newest first.
func (h *DashboardHandler) HandleGetPromptTemplateVersions(w http.ResponseWriter, r *http.Request) {
	slug := getURLParam(r, "slug")
	rows, err := h.Repo.ListPromptTemplateVersions(r.Context(), slug)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(rows) == 0 {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "Unknown template: "+slug)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, rows)
}

// HandleRollbackPromptTemplate handles POST /api/prompts/{slug}/rollback:
// body {"version": N} makes a retained version the active one.
func (h *DashboardHandler) HandleRollbackPromptTemplate(w http.ResponseWriter, r *http.Request) {
	slug := getURLParam(r, "slug")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()
	var req struct {
		Version int64 `json:"version"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Version <= 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing version")
		return
	}
	row, err := h.Repo.RollbackPromptTemplate(r.Context(), slug, req.Version)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, row)
}
