package dashboard

import (
	"context"
	"io"
	"net/http"
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"9router/proxy/internal/customjson"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

// HandleCreateProviderNode handles POST /api/provider-nodes.
//
// Mirrors upstream src/app/api/provider-nodes/route.js, with one addition:
// the id tail is the caller's `urlSuffix` when supplied, so the provider id is
// "openai-compatible-chat-<suffix>" instead of "openai-compatible-chat-<uuid>".
// An empty suffix keeps the random id upstream generates.
func (h *DashboardHandler) HandleCreateProviderNode(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Name       string         `json:"name"`
		Prefix     string         `json:"prefix"`
		APIType    string         `json:"apiType"`
		BaseURL    string         `json:"baseUrl"`
		Type       string         `json:"type"`
		URLSuffix  string         `json:"urlSuffix"`
		CustomJSON jsontext.Value `json:"customJson"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	req.Prefix = strings.TrimSpace(req.Prefix)
	req.BaseURL = strings.TrimSpace(req.BaseURL)
	if req.Name == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	nodeType := req.Type
	if nodeType == "" {
		nodeType = "openai-compatible"
	}
	// A prefix is the alias every model this node serves is published under, so
	// two owners of one prefix is not a cosmetic clash: resolution walks the
	// registry aliases first, so a node claiming `gh` shadows GitHub Copilot
	// entirely and its models answer from the wrong upstream. Refuse rather
	// than let the operator discover it from a misrouted request.
	//
	// Leaving it blank is allowed for the chat-compatible providers: the node
	// then publishes its models under its own id (models_list falls back to
	// the provider id when no prefix is registered), so nothing resolves to an
	// empty namespace. custom-embedding keeps the requirement — its catalog is
	// addressed as `<prefix>/<model>` everywhere and a blank prefix would make
	// two embedding nodes indistinguishable.
	if req.Prefix == "" && nodeType == "custom-embedding" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "prefix is required")
		return
	}
	if conflict := h.providerNodePrefixConflict(req.Prefix, ""); conflict != "" {
		handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":    "Prefix \"" + req.Prefix + "\" is already used by " + conflict + ". Choose a different prefix.",
			"code":     "PREFIX_CONFLICT",
			"prefix":   req.Prefix,
			"conflict": conflict,
		})
		return
	}

	apiType := req.APIType
	if apiType == "" {
		apiType = "chat"
	}

	_, defaultBaseURL := providerNodeLiterals(nodeType, apiType)
	if req.BaseURL == "" {
		req.BaseURL = defaultBaseURL
	}
	// Validate a custom JSON node's configuration before storing it, so a bad
	// template or header fails fast instead of being persisted.
	var customJSON jsontext.Value
	if nodeType == "openai-compatible" && apiType == customjson.APIType {
		cfg, err := customjson.Normalize(req.CustomJSON, req.BaseURL)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		customJSON = cfg.Marshal()
	}
	// The same URL gate HandleValidateProviderNode applies, and it runs after the
	// default is filled in so a body that omits baseUrl (which means "the
	// provider's own endpoint") is not refused for having none. Cloud metadata
	// is always refused. A private/LAN base URL is refused only while the
	// operator has switched private networking off
	// (ALLOW_PRIVATE_NETWORKING=false): with it on — the default — a self-hosted
	// or LAN provider is a normal upstream and this write gate is the only check
	// its base URL passes. The dial-time socket guard is NOT a backstop while the
	// switch is on: proxy.NewSafeTransport's ControlContext returns before it
	// examines any address, so it refuses nothing on this path.
	if !isValidHTTPURL(req.BaseURL) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Base URL must be an absolute http(s) URL")
		return
	}
	if handlerutil.IsCloudMetadataURL(r.Context(), req.BaseURL) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Base URL is not allowed")
		return
	}
	if !nodeRequestIsLocal(r) && !proxy.IsPrivateNetworkingAllowed() {
		if err := handlerutil.AssertPublicURL(req.BaseURL); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "Base URL is not allowed")
			return
		}
	}
	id, suffix, ok := h.resolveProviderNodeID(w, nodeType, apiType, req.URLSuffix, "")
	if !ok {
		return
	}
	// A blank prefix is filled only now, because the value it is filled from —
	// the URL suffix — is not settled until the id resolves above. The conflict
	// guard already ran on any prefix the operator typed; this call checks the
	// derived one, and never rewrites a prefix they chose.
	if nodeType != "custom-embedding" {
		req.Prefix = h.fillBlankPrefix(req.Prefix, suffix, "")
	}

	dataBytes, _ := json.Marshal(map[string]any{
		"prefix":     req.Prefix,
		"apiType":    apiType,
		"baseUrl":    req.BaseURL,
		"customJson": customJSON,
	})

	node, err := h.Repo.CreateProviderNode(id, nodeType, req.Name, string(dataBytes))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusCreated, map[string]any{
		"node": ProviderNodeResponse{
			ID:                 node.ID,
			Type:               nodeType,
			Name:               req.Name,
			Prefix:             req.Prefix,
			APIType:            apiType,
			BaseURL:            req.BaseURL,
			CustomJSON:         customJSON,
			URLSuffix:          suffix,
			URLSuffixGenerated: suffix == "",
			CreatedAt:          node.CreatedAt,
			UpdatedAt:          node.UpdatedAt,
		},
	})
}

// HandleUpdateProviderNode handles PUT /api/provider-nodes/{id}.
// Mirrors upstream src/app/api/provider-nodes/[id]/route.js: name and prefix
// are required, apiType is validated only for openai-compatible nodes, and the
// base URL is sanitized (strip /messages for anthropic-compatible,
// /embeddings for custom-embedding). Attached connections inherit the new
// prefix/apiType/baseUrl/nodeName into their providerSpecificData.
//
// A changed `urlSuffix` renames the provider id. Upstream cannot do this — its
// id is fixed at creation — so the rename is additive here: the response
// carries the new id and the dashboard navigates to it, because the URL the
// user is looking at stops resolving the moment the row moves.
func (h *DashboardHandler) HandleUpdateProviderNode(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing node id")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()
	var req struct {
		Name       string         `json:"name"`
		Prefix     string         `json:"prefix"`
		APIType    string         `json:"apiType"`
		BaseURL    string         `json:"baseUrl"`
		URLSuffix  string         `json:"urlSuffix"`
		CustomJSON jsontext.Value `json:"customJson"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	node, nodeData, err := h.Repo.GetProviderNodeByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "provider node not found")
		return
	}
	name := strings.TrimSpace(req.Name)
	prefix := strings.TrimSpace(req.Prefix)
	baseURL := strings.TrimSpace(req.BaseURL)
	if name == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	nodeType := ""
	if node.Type != nil {
		nodeType = *node.Type
	}
	// Same rule as create: the chat-compatible providers may leave the prefix
	// blank and publish under the node id; custom-embedding still needs one.
	if prefix == "" && nodeType == "custom-embedding" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "prefix is required")
		return
	}
	// Same rule as create: a prefix is the alias every model this node serves is
	// published under, and resolution walks the registry aliases first, so a
	// collision silently shadows the other owner. The node being edited is
	// excluded — keeping its own prefix across an unrelated edit is not a
	// conflict.
	if conflict := h.providerNodePrefixConflict(prefix, id); conflict != "" {
		handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":    "Prefix \"" + prefix + "\" is already used by " + conflict + ". Choose a different prefix.",
			"code":     "PREFIX_CONFLICT",
			"prefix":   prefix,
			"conflict": conflict,
		})
		return
	}
	if nodeType == "openai-compatible" && req.APIType != "chat" && req.APIType != "responses" && req.APIType != customjson.APIType {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid OpenAI compatible API type")
		return
	}
	if baseURL == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "base URL is required")
		return
	}
	if nodeType == "anthropic-compatible" {
		baseURL = strings.TrimSuffix(baseURL, "/")
		baseURL = strings.TrimSuffix(baseURL, "/messages")
	}
	if nodeType == "custom-embedding" {
		baseURL = strings.TrimSuffix(baseURL, "/")
		baseURL = strings.TrimSuffix(baseURL, "/embeddings")
	}
	apiType := ""
	if nodeData != nil {
		apiType = nodeData.APIType
	}
	if nodeType == "openai-compatible" {
		apiType = req.APIType
	}
	// Validate a custom JSON node's configuration before storing it, so a bad
	// template or header fails fast instead of being persisted.
	var customJSON jsontext.Value
	if nodeType == "openai-compatible" && apiType == customjson.APIType {
		cfg, err := customjson.Normalize(req.CustomJSON, baseURL)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		customJSON = cfg.Marshal()
	}

	// An apiType change does not rename the node. Upstream's id is immutable,
	// so there the two simply drift apart (docs/PARITY-REMAINING.md) and every
	// reader takes the apiType from the data blob, not from the id. Keeping
	// that behaviour also keeps the suffix the user typed across the edit,
	// which is the whole point of the field.
	newID, suffix, ok := h.resolveProviderNodeID(w, nodeType, apiType, req.URLSuffix, id)
	if !ok {
		return
	}
	renamedID, ok := h.applyProviderNodeRename(w, id, newID)
	if !ok {
		return
	}
	// Same fill as create, once the suffix is settled. excludeID is the node
	// being edited: its own stored prefix must not read as a collision with
	// itself when the derived value happens to equal what it already carries.
	if nodeType != "custom-embedding" {
		prefix = h.fillBlankPrefix(prefix, suffix, id)
	}

	dataBytes, _ := json.Marshal(map[string]any{
		"prefix":     prefix,
		"apiType":    apiType,
		"baseUrl":    baseURL,
		"customJson": customJSON,
	})
	updated, err := h.Repo.UpdateProviderNode(renamedID, name, string(dataBytes))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	syncNodeConnections(r.Context(), h, renamedID, prefix, apiType, nodeType, baseURL, name, customJSON)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"node": ProviderNodeResponse{
			ID:                 updated.ID,
			Type:               nodeType,
			Name:               name,
			Prefix:             prefix,
			APIType:            apiType,
			BaseURL:            baseURL,
			CustomJSON:         customJSON,
			URLSuffix:          suffix,
			URLSuffixGenerated: suffix == "",
			CreatedAt:          updated.CreatedAt,
			UpdatedAt:          updated.UpdatedAt,
		},
	})
}

// syncNodeConnections propagates edited node fields into the
// providerSpecificData of every attached connection, mirroring upstream
// updateProviderConnection calls after updateProviderNode.
func syncNodeConnections(ctx context.Context, h *DashboardHandler, nodeID, prefix, apiType, nodeType, baseURL, nodeName string, customJSON jsontext.Value) {
	conns, err := h.Repo.GetProviderConnections(nodeID, false)
	if err != nil || len(conns) == 0 {
		return
	}
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		dataMap := make(map[string]any)
		if conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &dataMap)
		}
		psd, _ := dataMap["providerSpecificData"].(map[string]any)
		if psd == nil {
			psd = make(map[string]any)
		}
		psd["prefix"] = prefix
		if nodeType == "openai-compatible" {
			psd["apiType"] = apiType
		} else {
			delete(psd, "apiType")
		}
		// Switching a node back to Chat Completions or Responses removes the
		// business template from every connection, not just from the node.
		if len(customJSON) == 0 {
			delete(psd, "customJson")
		} else {
			var decoded map[string]any
			if json.Unmarshal(customJSON, &decoded) != nil {
				delete(psd, "customJson")
			} else {
				psd["customJson"] = decoded
			}
		}
		psd["baseUrl"] = baseURL
		psd["nodeName"] = nodeName
		dataMap["providerSpecificData"] = psd
		dataBytes, err := json.Marshal(dataMap)
		if err != nil {
			continue
		}
		_ = h.Repo.UpdateConnectionData(ctx, conn.ID, string(dataBytes))
	}
}
