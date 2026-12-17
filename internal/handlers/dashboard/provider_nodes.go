package dashboard

import (
	"net/http"
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// ProviderNodeResponse is the JSON representation of a provider node with unpacked data fields.
type ProviderNodeResponse struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Prefix  string `json:"prefix,omitempty"`
	APIType string `json:"apiType,omitempty"`
	BaseURL string `json:"baseUrl,omitempty"`
	// URLSuffix is the custom tail of the provider id, without the
	// "openai-compatible-chat-" literal in front of it. It is empty for a node
	// created before the field existed, whose id ends in a random uuid the
	// dashboard therefore reports as generated rather than as a suffix the
	// user can edit back.
	URLSuffix string `json:"urlSuffix,omitempty"`
	// URLSuffixGenerated marks an id whose tail is the random fallback, so the
	// dashboard can render it read-only instead of offering an edit that would
	// look like it was discarding a value the user never set.
	URLSuffixGenerated bool   `json:"urlSuffixGenerated"`
	CreatedAt          string `json:"createdAt"`
	UpdatedAt          string `json:"updatedAt"`
	// CustomJSON is the request template and response mapping of a custom
	// JSON node (apiType "custom-json"); absent for every other node.
	CustomJSON jsontext.Value `json:"customJson,omitempty"`
	// Limits is the node's capacity policy plus the usage it is measured against
	// (PR4). The list fills it for every node so the editor never has to make a
	// second call to discover what a node is currently allowed.
	Limits *ProviderNodeLimitsResponse `json:"limits,omitempty"`
}

// HandleGetProviderNodes handles GET /api/provider-nodes.
func (h *DashboardHandler) HandleGetProviderNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.Repo.GetProviderNodes()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// One query for every policy and one for every usage, rather than a read per
	// node: the list is the dashboard's node page, and a per-node read there
	// would be N+1 on every load.
	policies, err := h.Repo.ListProviderLimits(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	usage, err := h.Repo.ProviderTokenUsageByNode(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	res := make([]ProviderNodeResponse, 0, len(nodes))
	for _, n := range nodes {
		nodeType := ""
		if n.Type != nil {
			nodeType = *n.Type
		}
		nodeName := ""
		if n.Name != nil {
			nodeName = *n.Name
		}

		item := ProviderNodeResponse{
			ID:        n.ID,
			Type:      nodeType,
			Name:      nodeName,
			CreatedAt: n.CreatedAt,
			UpdatedAt: n.UpdatedAt,
		}

		// The suffix is not a stored column — it is whatever the id carries
		// after the type literal — so the list derives it the same way the
		// create/update handlers composed it.
		item.URLSuffix, item.URLSuffixGenerated = providerNodeSuffixOf(n.ID)
		// Only a node with an armed budget pays the spend read, so the list
		// stays one policy query + one usage query for the common case.
		var spendState *budget.Assessment
		if policy := policies[n.ID]; policy.CostLimitMicros > 0 {
			state, err := h.assessProviderBudget(r.Context(), n.ID, policy)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			spendState = state
		}
		limits := h.providerNodeLimitsFrom(n.ID, policies[n.ID], usage[n.ID], spendState)
		item.Limits = &limits

		if n.Data != "" {
			var dataObj struct {
				Prefix     string         `json:"prefix"`
				APIType    string         `json:"apiType"`
				BaseURL    string         `json:"baseUrl"`
				CustomJSON jsontext.Value `json:"customJson"`
			}
			if err := json.Unmarshal([]byte(n.Data), &dataObj); err == nil {
				item.Prefix = dataObj.Prefix
				item.APIType = dataObj.APIType
				item.BaseURL = dataObj.BaseURL
				item.CustomJSON = dataObj.CustomJSON
			}
		}

		res = append(res, item)
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"nodes": res,
	})
}

// HandleDeleteProviderNode handles DELETE /api/provider-nodes/{id}.
func (h *DashboardHandler) HandleDeleteProviderNode(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing node id")
		return
	}

	if err := h.Repo.DeleteProviderNode(r.Context(), id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The node's models stop resolving the moment the row is gone, so every
	// combo a rule put them into must drop them. The candidate builder treats
	// an alias with no node behind it as not live, which is what makes this
	// pass remove exactly those members.
	h.reconcileSmartCombosBestEffort(r.Context(), "provider node deleted")
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

// providerNodePrefixConflict reports what already owns a prefix, or "" when the
// prefix is free.
//
// Two owners of one prefix is not cosmetic. A prefix is the alias every model a
// node serves is published under, and model resolution walks the registry
// aliases first (`resolveProviderAlias`), so a node claiming `gh` shadows GitHub
// Copilot entirely — every `gh/*` request answers from the wrong upstream with
// no error anywhere. The same applies to another node: two nodes sharing a
// prefix make routing non-deterministic, and which one wins depends on map
// iteration order.
//
// excludeID is the node being edited, so keeping its own prefix across an
// unrelated edit is not reported as a conflict.
func (h *DashboardHandler) providerNodePrefixConflict(prefix, excludeID string) string {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return ""
	}
	// A registry alias wins resolution over any node, so claiming one is the
	// more damaging of the two collisions and is checked first. Membership is
	// read from the same set the dashboard receives, so the suggestion the
	// client shows and the refusal here can never disagree.
	if providers.IsReservedProviderPrefix(prefix) {
		if _, alias := providers.ProviderAliasMap[prefix]; alias {
			return "provider alias \"" + prefix + "\""
		}
		return "provider \"" + prefix + "\""
	}
	nodes, err := h.Repo.GetProviderNodes()
	if err != nil {
		// A lookup failure must not block the write: the create/update path
		// already validated everything else, and refusing on a transient read
		// error would strand an operator mid-edit. The worst case is the
		// collision this check exists to prevent, which the old behaviour had
		// anyway.
		return ""
	}
	for _, n := range nodes {
		if n == nil || n.ID == excludeID {
			continue
		}
		_, data, err := h.Repo.GetProviderNodeByID(n.ID)
		if err != nil || data == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(data.Prefix), prefix) {
			return "provider node \"" + providerNodeName(n) + "\""
		}
	}
	return ""
}

// providerNodeName is the label shown to the operator for a node.
func providerNodeName(n *models.ProviderNode) string {
	if n != nil && n.Name != nil && strings.TrimSpace(*n.Name) != "" {
		return *n.Name
	}
	if n != nil {
		return n.ID
	}
	return ""
}
