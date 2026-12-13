package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/handlerutil"
)

// createConnectionRequest is the POST /api/connections body. Beyond the legacy
// id/provider/authType/name/apiKey/data fields it accepts what the dashboard
// add-key modal sends, mirroring upstream POST /api/providers: priority,
// providerSpecificData, testStatus and proxyPoolId.
type createConnectionRequest struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	AuthType     string `json:"authType"`
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	APIKey       string `json:"apiKey"`
	TestStatus   string `json:"testStatus"`
	ProxyPoolID  string `json:"proxyPoolId"`
	Priority     *int   `json:"priority"`
	DefaultModel string `json:"defaultModel"`
	// IgnoreRateLimit carries the operator's bypass flag straight into the
	// data blob, mirroring what PUT /api/connections/{id} accepts.
	IgnoreRateLimit      bool           `json:"ignoreRateLimit"`
	ProviderSpecificData map[string]any `json:"providerSpecificData"`
	Data                 any            `json:"data"`
	// AllowOverwrite (or its legacy `overwrite` spelling) states that a
	// name collision is intended. A request carrying an id is already an
	// explicit edit and never needs the flag.
	AllowOverwrite bool `json:"allowOverwrite"`
	Overwrite      bool `json:"overwrite"`
	// Replace states that a duplicate-account collision is intended: the
	// existing connection is refreshed in place instead of a second row being
	// inserted for the same account.
	Replace                bool `json:"replace"`
	AllowPrivateNetworking bool `json:"allowPrivateNetworking"`
}

// isCompatibleNodeProviderID reports whether providerID names a custom
// provider node rather than a registry provider.
func isCompatibleNodeProviderID(providerID string) bool {
	return strings.HasPrefix(providerID, "openai-compatible-") ||
		strings.HasPrefix(providerID, "anthropic-compatible-") ||
		strings.HasPrefix(providerID, "custom-embedding-")
}

// HandleCreateConnection handles POST /api/connections.
// Builds the connection data payload (apiKey + providerSpecificData +
// testStatus + proxyPoolId) and inserts the row with an explicit priority.
func (h *DashboardHandler) HandleCreateConnection(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req createConnectionRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	if req.Provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider")
		return
	}
	// An id in the body means the caller is editing a known connection; its
	// absence is what makes this a create, and a create must not quietly
	// replace an existing one.
	explicitID := req.ID != ""
	if !explicitID {
		req.ID = uuid.New().String()
	}
	if req.AuthType == "" {
		req.AuthType = "apikey"
	}
	name := req.Name
	if name == "" {
		name = req.DisplayName
	}

	dataMap, rawData := decodeConnectionData(req.Data)
	if dataMap == nil {
		dataMap = make(map[string]any)
	}

	apiKey := req.APIKey
	if apiKey == "" {
		if k, ok := dataMap["apiKey"].(string); ok {
			apiKey = k
		}
	}
	if apiKey != "" {
		// gemini-web's credential is the whole site Cookie header, and the
		// modal hands it over as apiKey. A paste is often a Cookie-Editor JSON
		// export, so render it once here: the row, every later probe and every
		// chat turn then read the header form. A malformed export is refused at
		// the boundary rather than stored and sent to the site as a header it
		// cannot read. deepseek-web, grok-web, perplexity-web and uc-web are
		// excluded: their apiKey is a token or a single cookie value, not a
		// header, so the JSON-cookie parser must not read it.
		if req.Provider == "gemini-web" {
			normalized, err := browsercookies.NormalizeCookieHeaderInput(apiKey)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			apiKey = normalized
		}
		dataMap["apiKey"] = apiKey
	}
	if len(req.ProviderSpecificData) > 0 {
		dataMap["providerSpecificData"] = req.ProviderSpecificData
	}
	if req.TestStatus != "" {
		dataMap["testStatus"] = req.TestStatus
	}
	if req.ProxyPoolID != "" {
		dataMap["proxyPoolId"] = req.ProxyPoolID
	}
	// Upstream POST /api/providers stores the compatible node's default model
	// alongside the key (AddApiKeyModal sends defaultModel for compatible nodes).
	if req.DefaultModel != "" {
		dataMap["defaultModel"] = req.DefaultModel
	}
	if req.AllowPrivateNetworking {
		dataMap["allowPrivateNetworking"] = true
	}
	if req.IgnoreRateLimit {
		dataMap["ignoreRateLimit"] = true
	}

	// Upstream POST /api/providers rebuilds providerSpecificData from the node
	// row for compatible providers: the node owns the public prefix, endpoint
	// and name. If a connection is stored without them, /v1/models falls back
	// to the internal "openai-compatible-chat-<uuid>" id, which is not a model
	// alias any client can use. Keep unrelated keys the modal sent (for example
	// assignedModel) while replacing the node-owned ones.
	if isCompatibleNodeProviderID(req.Provider) {
		node, nodeData, err := h.Repo.GetProviderNodeByID(req.Provider)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if node == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Provider node not found")
			return
		}
		if nodeData == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Provider node data is invalid")
			return
		}
		psd, _ := dataMap["providerSpecificData"].(map[string]any)
		if psd == nil {
			psd = make(map[string]any)
		}
		psd["prefix"] = nodeData.Prefix
		nodeType := ""
		if node.Type != nil {
			nodeType = *node.Type
		}
		if nodeType == "openai-compatible" {
			psd["apiType"] = nodeData.APIType
		} else {
			delete(psd, "apiType")
		}
		psd["baseUrl"] = nodeData.BaseURL
		if node.Name != nil {
			psd["nodeName"] = *node.Name
		}
		// Switching a node back to Chat Completions or Responses removes the
		// business template from the connection; a custom JSON node's template
		// is copied in from the node row, not taken from what the client sent.
		setConnCustomJSON(psd, storedCustomJSON(nodeData.APIType, nodeData.CustomJSON))
		dataMap["providerSpecificData"] = psd
	}

	dataStr := rawData
	if len(dataMap) > 0 {
		encoded, err := json.Marshal(dataMap)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode connection data")
			return
		}
		dataStr = string(encoded)
	}

	// A create that reuses a name that is already in use used to replace the
	// stored key without a word: a script naming rows "Key 1", "Key 2", … kept
	// the existing pool entries and handed back a success. A caller that means
	// "change the key behind this name" passes an id or an explicit overwrite;
	// everyone else gets a typed 409 naming the row that would have been
	// replaced. #4311
	if !explicitID && req.AuthType == "apikey" && name != "" {
		existing, err := h.Repo.GetProviderConnectionByName(req.Provider, req.AuthType, name)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if existing != nil {
			if !req.AllowOverwrite && !req.Overwrite {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "A connection named \"" + name + "\" already exists for provider \"" +
						req.Provider + "\". Pass allowOverwrite: true to replace it.",
					"code":         "PROVIDER_NAME_CONFLICT",
					"existingId":   existing.ID,
					"existingName": existing.Name,
				})
				return
			}
			// Overwriting rewrites the row in place, keeping its id and its
			// place in the rotation; adding a second row with the same name would
			// leave the account picker with two candidates it cannot tell apart.
			if err := h.Repo.ReplaceProviderConnectionPayload(r.Context(), existing.ID, name, dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":   "ok",
				"id":       existing.ID,
				"replaced": existing.ID,
			})
			return
		}
	}

	// Re-running an OAuth flow for an account that is already connected used to
	// insert a second row. That is not cosmetic: the account fallback logic
	// walks connections in order and locks the failing one per model, so a
	// duplicate makes the router "fall back" to the same account's quota and
	// lock it twice.
	//
	// The default is to refuse with a 409 naming the row that already holds
	// this account, so the UI can offer "update that account instead" rather
	// than dead-ending. `replace: true` refreshes the existing connection in
	// place, keeping its id and priority and clearing the model locks that
	// described the old token.
	if !explicitID {
		if dup, dupData := h.findDuplicateConnection(req.Provider, dataMap); dup != nil {
			if !req.Replace {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "This account is already connected.",
					"code":  "duplicate",
					"duplicate": map[string]any{
						"existingId":   dup.ID,
						"existingName": connectionDisplayName(dup),
						"identityKind": IdentityOf(req.Provider, dupData).Kind,
					},
				})
				return
			}
			// Replace in place: the old failure state described the old token,
			// so keeping it would leave a healthy account cooling down.
			if err := h.Repo.ClearConnectionModelLocks(r.Context(), dup.ID); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if err := h.Repo.ReplaceProviderConnectionPayload(r.Context(), dup.ID, connectionDisplayName(dup), dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":     "ok",
				"id":         dup.ID,
				"replaced":   true,
				"connection": sanitizeProviderConnection(dup),
			})
			return
		}
	}

	if err := h.Repo.CreateProviderConnectionFull(r.Context(), req.ID, req.Provider, req.AuthType, name, req.Priority, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     req.ID,
	})
}

// decodeConnectionData normalises the legacy `data` field into a mutable map
// plus the raw string form for payloads that are not a JSON object (those are
// stored verbatim, as before).
func decodeConnectionData(data any) (map[string]any, string) {
	switch d := data.(type) {
	case nil:
		return nil, ""
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(d), &m); err == nil {
			return m, ""
		}
		return nil, d
	case map[string]any:
		return d, ""
	default:
		encoded, err := json.Marshal(d)
		if err != nil {
			return nil, ""
		}
		var m map[string]any
		if err := json.Unmarshal(encoded, &m); err == nil {
			return m, ""
		}
		return nil, string(encoded)
	}
}
