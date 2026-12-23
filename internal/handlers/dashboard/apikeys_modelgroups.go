package dashboard

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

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

func validateModelGroupMembers(models []string) error {
	for _, m := range models {
		if strings.Contains(m, ",") {
			return fmt.Errorf("model group member %q must not contain a comma", m)
		}
	}
	return nil
}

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
