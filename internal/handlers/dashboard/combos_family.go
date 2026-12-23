package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

const autoFamilyComboKind = "auto-family"

const minFamilyMembers = 2

func (h *DashboardHandler) HandleAutoFamilyCombos(w http.ResponseWriter, r *http.Request) {
	groups, err := h.usableModelFamilies(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	created := make([]string, 0, len(groups))
	for family, members := range groups {
		if len(members) < minFamilyMembers {
			continue
		}
		modelsJSON, err := json.Marshal(members)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode models")
			return
		}
		id := autoFamilyComboID(family)
		name := "Auto: " + family
		existing, err := h.Repo.GetComboById(id)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if existing == nil {
			if err := h.Repo.CreateCombo(id, name, autoFamilyComboKind, string(modelsJSON), "fallback", ""); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		} else if err := h.Repo.UpdateCombo(id, name, autoFamilyComboKind, string(modelsJSON), "fallback", ""); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		created = append(created, family)
	}
	sort.Strings(created)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"created": created,
		"count":   len(created),
	})
}

func (h *DashboardHandler) usableModelFamilies(ctx context.Context) (map[string][]string, error) {
	conns, err := h.Repo.GetProviderConnections("", true)
	if err != nil {
		return nil, fmt.Errorf("usableModelFamilies: list connections: %w", err)
	}
	active := make(map[string]struct{}, len(conns))
	for _, c := range conns {
		active[c.Provider] = struct{}{}
	}
	disabled, err := h.disabledModelsByAlias()
	if err != nil {
		return nil, fmt.Errorf("usableModelFamilies: disabled models: %w", err)
	}
	custom, err := h.customLLMModels()
	if err != nil {
		return nil, fmt.Errorf("usableModelFamilies: custom models: %w", err)
	}

	groups := make(map[string][]string)
	for providerID := range active {
		alias := providers.GetProviderAlias(providerID)
		for _, modelID := range providers.GetProviderModels(providerID) {
			if !isUsableChatModel(providerID, modelID, disabled[alias]) {
				continue
			}
			key := alias + "/" + modelID
			family := modelFamily(modelID)
			groups[family] = appendUnique(groups[family], key)
		}
	}
	// Custom models are first-class: a model the user added for a provider joins
	// its family too, so a hand-added gateway model can backstop the catalog.
	for _, key := range custom {
		alias, model := splitAliasModel(key)
		groups[modelFamily(model)] = appendUnique(groups[modelFamily(model)], alias+"/"+model)
	}

	for family := range groups {
		sort.Strings(groups[family])
	}
	return groups, nil
}

func isUsableChatModel(providerID, modelID string, disabled map[string]struct{}) bool {
	if providers.GetProviderModelKind(providerID, modelID) != "" {
		return false
	}
	if isEmbeddingModel(modelID) {
		return false
	}
	if _, off := disabled[modelID]; off {
		return false
	}
	return true
}

func isEmbeddingModel(modelID string) bool {
	m := strings.ToLower(modelID)
	return strings.Contains(m, "embedding")
}

var versionToken = regexp.MustCompile(`^v?\d+(\.\d+)*$`)

var letterDigitToken = regexp.MustCompile(`^[a-z]\d+(\.\d+)*$`)

var familyFlagWords = map[string]bool{
	"preview": true, "exp": true, "experimental": true,
	"beta": true, "latest": true, "free": true, "auto": true,
}

func appendUnique(members []string, id string) []string {
	for _, m := range members {
		if m == id {
			return members
		}
	}
	return append(members, id)
}

func splitAliasModel(aliasModel string) (alias, model string) {
	slash := strings.LastIndex(aliasModel, "/")
	if slash < 0 {
		return "", aliasModel
	}
	return aliasModel[:slash], aliasModel[slash+1:]
}

func modelFamily(modelID string) string {
	lower := strings.ToLower(modelID)

	// Drop a free-tier marker ("model:free") so free and paid versions group.
	lower = strings.TrimSuffix(lower, ":free")

	parts := strings.Split(lower, "-")
	kept := make([]string, 0, len(parts))
	for i, p := range parts {
		if p == "" {
			continue
		}
		if versionToken.MatchString(p) || familyFlagWords[p] {
			continue
		}
		if i > 0 && letterDigitToken.MatchString(p) {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		// Nothing identifiable (e.g. a pure version id); keep the original so
		// the model is not silently merged into an empty family.
		return lower
	}
	return strings.Join(kept, "-")
}

func autoFamilyComboID(family string) string {
	safe := strings.NewReplacer("/", "-", ":", "-", " ", "-").Replace(family)
	return autoFamilyComboKind + "-" + safe
}

func (h *DashboardHandler) disabledModelsByAlias() (map[string]map[string]struct{}, error) {
	kv, err := h.Repo.GetKVScope("disabledModels")
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]struct{}, len(kv))
	for alias, raw := range kv {
		var arr []string
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			// Some rows store a bare scalar; treat as a single entry.
			out[alias] = map[string]struct{}{raw: {}}
			continue
		}
		set := make(map[string]struct{}, len(arr))
		for _, m := range arr {
			set[m] = struct{}{}
		}
		out[alias] = set
	}
	return out, nil
}

func (h *DashboardHandler) customLLMModels() ([]string, error) {
	kv, err := h.Repo.GetKVScope("customModels")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(kv))
	for key, raw := range kv {
		// Key shape is "alias|model|type".
		parts := strings.Split(key, "|")
		if len(parts) < 3 || parts[2] != "llm" {
			continue
		}
		var entry struct {
			ProviderAlias string `json:"providerAlias"`
			ID            string `json:"id"`
		}
		if err := json.Unmarshal([]byte(raw), &entry); err == nil && entry.ID != "" {
			alias := entry.ProviderAlias
			if alias == "" {
				alias = parts[0]
			}
			out = append(out, alias+"/"+entry.ID)
			continue
		}
		if parts[0] != "" && parts[1] != "" {
			out = append(out, parts[0]+"/"+parts[1])
		}
	}
	sort.Strings(out)
	return out, nil
}
