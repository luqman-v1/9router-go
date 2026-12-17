package dashboard

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// Model access groups (#2717): named sets of model patterns an API key's
// allowlist references as `group:<name>`. Membership resolves at request time
// inside GetAllowedModelsContext, so editing a group re-scopes every key
// holding it without rewriting any allowlist row — the LiteLLM
// model_access_group promise, one namespace beside the per-key patterns.
//
// Group bodies reuse parseModelAllowlist (the flat models editor's parser), so
// a group's members are validated, bounded and cleaned exactly like a key's
// allowlist: the same 200-entry / 256-character limits, the same trimming.

// validateModelGroupName applies the repository's name rules at the door, so
// the operator gets a 400 that names the fix instead of a 500 blaming
// storage. The repo re-checks (it is a trust boundary of its own).
func validateModelGroupName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("model group name must not be empty")
	}
	if strings.Contains(name, ",") {
		return "", fmt.Errorf("model group name must not contain a comma")
	}
	return name, nil
}

// validateModelGroupMembers rejects a member the comma-joined storage could
// not round-trip, for the same reason.
func validateModelGroupMembers(models []string) error {
	for _, m := range models {
		if strings.Contains(m, ",") {
			return fmt.Errorf("model group member %q must not contain a comma", m)
		}
	}
	return nil
}

// HandleListModelGroups handles GET /api/model-groups.
func (h *DashboardHandler) HandleListModelGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := h.Repo.GetModelAccessGroups()
	if err != nil {
		log.Error("apikeys", "read model access groups failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read model access groups")
		return
	}
	// Each row is {"name", "models"}; an empty membership is an empty array,
	// never null, so dashboard clients read it as a list.
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		models := g.Models
		if models == nil {
			models = []string{}
		}
		out = append(out, map[string]any{"name": g.Name, "models": models})
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"groups": out})
}

// HandleSetModelGroup handles PUT /api/model-groups/{name}. Upserts the
// group; an empty `models` list stores a group that resolves to nothing,
// which fails closed for every key holding it.
func (h *DashboardHandler) HandleSetModelGroup(w http.ResponseWriter, r *http.Request) {
	name, err := validateModelGroupName(getURLParam(r, "name"))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	allowed, err := parseModelAllowlist(body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateModelGroupMembers(allowed); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := h.Repo.SetModelAccessGroup(name, allowed); err != nil {
		log.Error("apikeys", "write model access group failed", "error", err, "name", name)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save model access group")
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"name":   name,
		"models": allowed,
	})
}

// HandleDeleteModelGroup handles DELETE /api/model-groups/{name}. Idempotent:
// deleting an unknown group is still ok, and keys still referencing it fail
// closed from that moment.
func (h *DashboardHandler) HandleDeleteModelGroup(w http.ResponseWriter, r *http.Request) {
	name, err := validateModelGroupName(getURLParam(r, "name"))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Repo.DeleteModelAccessGroup(name); err != nil {
		log.Error("apikeys", "delete model access group failed", "error", err, "name", name)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to delete model access group")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}
