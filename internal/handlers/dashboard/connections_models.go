package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/updater"
)

// HandleGetConnectionModels handles GET /api/providers/{id}/models.
// Mirrors upstream src/app/api/providers/[id]/models/route.js for
// OpenAI/Anthropic-compatible connections: the id is a connection id whose
// provider must be an openai-compatible-*/anthropic-compatible-* node. The
// node baseUrl is probed for GET /models (upstream parity: OpenAI uses
// Bearer, Anthropic strips a /messages suffix and sends x-api-key +
// anthropic-version plus Bearer). Other providers answer 400.
func (h *DashboardHandler) HandleGetConnectionModels(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}
	// Reopening the panel, a double click and the free-only press right after a
	// plain import all ask the same question within seconds. serve collapses
	// them into one upstream call and replays the answer for a minute, so the
	// second open of a 460-model catalogue is not another 2.6 s round trip.
	// Cache-Control: no-store below is set by the JSON writers; the replay sets
	// X-Models-Cache so a hit is visible in the network panel.
	liveModelsCatalog.serve(w, r, id, func(cw http.ResponseWriter, cr *http.Request) {
		h.writeConnectionModels(cw, cr, id)
	})
}

// providerSupportsModelListing mirrors the branch chain in
// writeConnectionModels: a provider is listable exactly when one of those
// branches handles it. The dashboard gates its "Check Latest Models" and
// "Import from /models" actions on the catalog's canListModels set, which is
// built from this predicate — a button that cannot work should not render,
// and a provider the backend can serve must not lose its button to a stale
// hand-copied list. A new listing branch must be added here in the same
// change; TestProviderSupportsModelListing pins the current set.
func providerSupportsModelListing(providerID string) bool {
	switch providerID {
	case "antigravity", "gemini-cli", "workbuddy", "zed", "claude", "anthropic",
		"qoder", "qoder-cn", "qoder-team", "minimax", providers.FreePiProviderID:
		return true
	}
	if isClineFamily(providerID) || isGitHubProvider(providerID) || isCodebuddyFamily(providerID) {
		return true
	}
	if strings.HasPrefix(providerID, "openai-compatible-") || strings.HasPrefix(providerID, "anthropic-compatible-") {
		return true
	}
	return providers.ModelsListURL(providerID) != ""
}

func (h *DashboardHandler) writeConnectionModels(w http.ResponseWriter, r *http.Request, id string) {
	// A 401 this handler writes is never the dashboard's own session expiry —
	// the auth middleware answers that before this handler runs. It is an
	// upstream provider rejecting the connection's credential (mirrored by the
	// branches below) or a local guard for a credential-less connection. The
	// SPA's API client reads any 401 as "session died" and navigates to the
	// login screen, and after the re-login it lands on the endpoint tab, so an
	// expired provider token silently threw the operator off the provider page
	// instead of showing the fetch failure. Serve it as a gateway error; the
	// body still names the upstream status for the operator.
	w = &modelsNotSessionError{ResponseWriter: w}

	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}
	var connData struct {
		APIKey               string         `json:"apiKey"`
		AccessToken          string         `json:"accessToken"`
		RefreshToken         string         `json:"refreshToken"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &connData)
	}
	// The Zed catalogue branch reads the same fields through a named type.
	zedData := &zedConnectionData{
		APIKey:               connData.APIKey,
		AccessToken:          connData.AccessToken,
		ProviderSpecificData: connData.ProviderSpecificData,
	}

	type modelItem struct {
		ID           string          `json:"id"`
		Name         string          `json:"name"`
		Capabilities map[string]bool `json:"capabilities,omitempty"`
	}

	if conn.Provider == "antigravity" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := "antigravity"
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":     "application/json",
			"Authorization":    "Bearer " + token,
			"User-Agent":       providers.AntigravityCLIUserAgent,
			"X-Client-Name":    "antigravity",
			"X-Client-Version": providers.AntigravityCLIVersion,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch antigravity models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var agResp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &agResp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from antigravity models")
			return
		}
		var modelsList []modelItem
		for k, m := range agResp.Models {
			// One filter for the picker and the quota panel: the old inline
			// check (IsInternal || chat_/tab_ prefix) let through image, TTS
			// and retired surfaces the backend still advertises, so the
			// picker offered models that answer 400/404.
			if !providers.IsDiscoverableAntigravityModel(k) {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	if conn.Provider == "gemini-cli" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := ""
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch gemini-cli models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var resp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from gemini-cli models")
			return
		}
		var modelsList []modelItem
		for k, m := range resp.Models {
			if m.IsInternal || strings.HasPrefix(k, "chat_") || strings.HasPrefix(k, "tab_") {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	// Cline / ClinePass. The full catalogue is published at /api/v1/models; the
	// subscription namespace lives only on the recommended feed, so the two are
	// resolved separately and kept disjoint — advertising a cline-pass/* id on the
	// free connection gets a 403 ENTITLEMENT_ERROR. Both take the 9Router identity
	// headers plus the WorkOS bearer for OAuth connections.
	if isClineFamily(conn.Provider) {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		// OAuth connections present the 9Router identity plus the WorkOS bearer
		// (upstream buildModelListHeaders); API-key connections send only
		// Accept + Authorization.
		var headers map[string]string
		if connData.AccessToken != "" {
			headers = providers.ClineIdentityHeaders(updater.CurrentVersion, map[string]string{"Accept": "application/json"})
		} else {
			headers = map[string]string{"Accept": "application/json"}
		}
		headers["Authorization"] = "Bearer " + clineAuthHeader(token)
		isPass := isClinePassProvider(conn.Provider)
		url := clineModelsURL
		if isPass {
			url = clineRecommendedModelsURL
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, url, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch cline models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var models []any
		if isPass {
			// The subscription namespace is only published on the recommended feed,
			// under its own key. Reading Data/Models here would find nothing.
			var rec struct {
				ClinePass []any `json:"clinePass"`
			}
			_ = json.Unmarshal(body, &rec)
			models = rec.ClinePass
		} else {
			var cat struct {
				Data   []any `json:"data"`
				Models []any `json:"models"`
			}
			_ = json.Unmarshal(body, &cat)
			models = cat.Data
			if len(models) == 0 {
				models = cat.Models
			}
			models = filterClineNamespace(models, false)
		}
		if !isPass {
			// The free tier is published on a separate feed: the catalogue carries no
			// cline-free/* ids at all. The feed is additive and a dead feed must never
			// take the catalogue down with it, so ids already present win.
			models = mergeClineFreeTier(models, clineFreeTierModels(r.Context()))
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, models),
		})
		return
	}

	// GitHub Copilot's catalogue is entitlement-shaped: each entry carries a
	// capabilities block and a policy block, and the account's rights are
	// expressed through them rather than through the id. Filtering on the id
	// alone advertises models the account is not entitled to, which then fail
	// upstream with 400.
	if isGitHubProvider(conn.Provider) {
		copilotModels, err := fetchCopilotCatalogModels(r.Context(), conn.Data)
		if err != nil {
			status := http.StatusBadGateway
			var usErr *upstreamStatusError
			if errors.As(err, &usErr) && usErr.Status != 0 {
				status = usErr.Status
			}
			handlerutil.WriteJSONError(w, status, "failed to fetch Copilot models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, copilotModels),
		})
		return
	}
	// CodeBuddy (both variants) exposes no /models route at all — probed live,
	// every candidate path answers 404 — so the generic branch reported "does
	// not support models listing" and the dashboard's fetch button was dead.
	// WorkBuddy, the Tencent sibling product, exposes no /models route either:
	// its own catalogue is served live from /v3/config by the branch below.
	// The catalogue CodeBuddy serves lives in the Go registry
	// (providers.ProviderModels), which is the same list the chat router serves,
	// so Import offers exactly what a request can reach.
	if isCodebuddyFamily(conn.Provider) {
		ids := codebuddyCatalogModels(conn.Provider)
		items := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{"id": id, "name": id})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
			"warning":      "CodeBuddy exposes no /models endpoint — using the built-in catalogue.",
		})
		return
	}
	// WorkBuddy publishes no /models route either, but its authenticated
	// /v3/config carries the account's own catalogue, so Import offers the
	// live roster rather than a static list (upstream decolua/9router
	// 91c02d64). A separate service from CodeBuddy: the CodeBuddy list is
	// never offered here, because ids CodeBuddy still serves are rejected by
	// WorkBuddy.
	if conn.Provider == "workbuddy" {
		items, ferr := fetchWorkbuddyModels(r.Context(), conn.Data)
		if ferr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch WorkBuddy models: "+ferr.Error())
			return
		}
		rows := make([]map[string]any, 0, len(items))
		for _, item := range items {
			rows = append(rows, map[string]any{"id": item.ID, "name": item.Name})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, rows),
		})
		return
	}
	// Cline / ClinePass publish live catalogues on their own host rather than a
	// plain /models URL, and the two namespaces are disjoint, so the branch
	// resolves which connection it is before fetching.
	if isClineFamily(conn.Provider) {
		items, warning, ferr := fetchClineModels(r.Context(), conn.Provider, conn.Data, clineCatalogTimeout)
		if ferr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Cline models: "+ferr.Error())
			return
		}
		payload := map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		}
		if warning != "" {
			payload["warning"] = warning
		}
		handlerutil.WriteJSON(w, http.StatusOK, payload)
		return
	}
	// Qoder's catalogue lives behind a COSY-signed gateway endpoint rather than
	// a plain /models URL, so it needs its own branch.
	if conn.Provider == "qoder" || conn.Provider == "qoder-cn" || conn.Provider == "qoder-team" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		qoderModels, err := fetchQoderCatalogModels(r.Context(), conn.Provider, token, connData.ProviderSpecificData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Qoder models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, qoderModels),
		})
		return
	}

	// Zed's catalogue is behind a two-layer auth: the account token is traded
	// for a short-lived LLM token first, so it needs its own branch rather
	// than the plain bearer /models fetch.
	if conn.Provider == "zed" {
		zedModels, err := fetchZedCatalogModels(r.Context(), conn, zedData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Zed models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, zedModels),
		})
		return
	}

	// MiniMax's catalogue is resolved live from both authenticated feeds
	// (OpenAI + Anthropic shapes) and merged over the static registry
	// (upstream bf0ad380a). Both feeds failing falls back to the static list
	// with a warning, so the picker never goes blank on a dead endpoint.
	if conn.Provider == "minimax" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		items, warning := fetchMiniMaxDashboardModels(r.Context(), token)
		payload := map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		}
		if warning != "" {
			payload["warning"] = warning
		}
		handlerutil.WriteJSON(w, http.StatusOK, payload)
		return
	}

	// OpenAI-compatible aggregators with a live /v1/models catalogue. The
	// connection's key is the only credential these need.
	if listURL := providers.ModelsListURL(conn.Provider); listURL != "" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		headers := map[string]string{"Authorization": "Bearer " + token}
		for k, v := range providers.ModelsListHeaders(conn.Provider) {
			headers[k] = v
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, listURL, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data   []any `json:"data"`
			Models []any `json:"models"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := listResp.Data
		if len(items) == 0 {
			items = listResp.Models
		}
		if conn.Provider == "nous" {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"provider":     conn.Provider,
				"connectionId": conn.ID,
				"models":       providers.NormalizeRoutedNousModels(items),
			})
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	// Free-pi's catalogue lives at GET /client-version (unauthenticated,
	// account-independent) rather than the standard /v1/models shape. The models
	// array's `id` is the value a request must send as `model`.
	if conn.Provider == providers.FreePiProviderID {
		cv, err := freePiFetchModelsFromClientVersion(r.Context(), connData.APIKey, connData.ProviderSpecificData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       cv,
		})
		return
	}

	if conn.Provider == "claude" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		headers := map[string]string{
			"Authorization":     "Bearer " + token,
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    "oauth-2025-04-20",
			"Content-Type":      "application/json",
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, "https://api.anthropic.com/v1/models?limit=1000", headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := make([]map[string]any, 0, len(listResp.Data))
		for _, m := range listResp.Data {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			items = append(items, map[string]any{
				"id":   m.ID,
				"name": name,
			})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	if conn.Provider == "anthropic" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		headers := map[string]string{
			"x-api-key":         token,
			"Anthropic-Version": "2023-06-01",
			"Content-Type":      "application/json",
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, "https://api.anthropic.com/v1/models", headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := make([]map[string]any, 0, len(listResp.Data))
		for _, m := range listResp.Data {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			items = append(items, map[string]any{
				"id":   m.ID,
				"name": name,
			})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	isOpenAI := strings.HasPrefix(conn.Provider, "openai-compatible-")
	isAnthropic := strings.HasPrefix(conn.Provider, "anthropic-compatible-")
	if !isOpenAI && !isAnthropic {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "provider "+conn.Provider+" does not support models listing")
		return
	}
	baseURL := ""
	if connData.ProviderSpecificData != nil {
		if v, ok := connData.ProviderSpecificData["baseUrl"].(string); ok {
			baseURL = strings.TrimSpace(v)
		}
	}
	if baseURL == "" {
		if _, nodeData, nerr := h.Repo.GetProviderNodeByID(conn.Provider); nerr == nil && nodeData != nil {
			baseURL = strings.TrimSpace(nodeData.BaseURL)
		}
	}
	if baseURL == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "no base URL configured for OpenAI compatible provider")
		return
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	headers := map[string]string{"Content-Type": "application/json"}
	// The OpenAI-compatible branch asks the same question the chat path asks:
	// where is this node's `/models` route? It is derived from the completed
	// chat route so both agree, including a bare host that gains `/v1`.
	var listURL string
	if isAnthropic {
		baseURL = strings.TrimSuffix(baseURL, "/messages")
		listURL = baseURL + "/models"
		headers["x-api-key"] = connData.APIKey
		headers["anthropic-version"] = "2023-06-01"
		headers["Authorization"] = "Bearer " + connData.APIKey
	} else {
		headers["Authorization"] = "Bearer " + connData.APIKey
		listURL = chat.CompatibleNodeModelsURL(baseURL)
	}
	status, body, err := validateProbeDo(r.Context(), http.MethodGet, listURL, headers, nil)
	if err != nil {
		statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
		handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
		return
	}
	if status != http.StatusOK {
		handlerutil.WriteJSONError(w, status, "failed to fetch models: "+http.StatusText(status))
		return
	}
	var parsed struct {
		Data   []any `json:"data"`
		Models []any `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid models response")
		return
	}
	models := parsed.Data
	if models == nil {
		models = parsed.Models
	}
	if models == nil {
		models = []any{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"provider":     conn.Provider,
		"connectionId": conn.ID,
		"models":       models,
	})
}

// modelsNotSessionError rewrites a 401 written by the models branches into a
// 502 so the SPA's API client does not read an upstream provider rejection as
// an expired dashboard session. See writeConnectionModels.
type modelsNotSessionError struct {
	http.ResponseWriter
}

func (m *modelsNotSessionError) WriteHeader(code int) {
	if code == http.StatusUnauthorized {
		code = http.StatusBadGateway
	}
	m.ResponseWriter.WriteHeader(code)
}

// clineFreeTierEndpoint publishes Cline's free tier. The main /api/v1/models
// catalogue carries no `cline-free/*` ids, so the tier has to come from here.
// Upstream: open-sse/services/clinepassModels.js (v0.5.91).
const clineFreeTierEndpoint = "https://api.cline.bot/api/v1/ai/cline/recommended-models"

func clineFreeTierModels(ctx context.Context) []any {
	status, body, err := validateProbeDo(
		ctx, http.MethodGet, clineFreeTierEndpoint,
		map[string]string{"Accept": "application/json"}, nil,
	)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var feed struct {
		Free []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"free"`
	}
	if err := json.Unmarshal(body, &feed); err != nil {
		return nil
	}
	out := make([]any, 0, len(feed.Free))
	for _, m := range feed.Free {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, map[string]any{"id": m.ID, "name": name})
	}
	return out
}

func mergeClineFreeTier(catalogue, free []any) []any {
	if len(free) == 0 {
		return catalogue
	}
	present := make(map[string]bool, len(catalogue))
	for _, m := range catalogue {
		if mm, ok := m.(map[string]any); ok {
			if id, ok := mm["id"].(string); ok {
				present[id] = true
			}
		}
	}
	for _, m := range free {
		mm, _ := m.(map[string]any)
		id, _ := mm["id"].(string)
		if !present[id] {
			catalogue = append(catalogue, m)
		}
	}
	return catalogue
}

// MiniMax live-discovery endpoints (upstream open-sse/services/minimaxModels.js).
// Variables so tests can assert the probe URLs without network access.
var (
	minimaxDashboardOpenAIURL    = "https://api.minimax.io/v1/models"
	minimaxDashboardAnthropicURL = "https://api.minimax.io/anthropic/v1/models"
)

// fetchMiniMaxDashboardModels resolves MiniMax's catalogue for the dashboard
// picker: both authenticated feeds are probed in parallel, merged by id
// (a feed's display_name wins), and layered over the static registry so
// non-chat entries (TTS/image) survive. Both feeds failing yields the static
// list plus a warning — the same fallback upstream serves.
func fetchMiniMaxDashboardModels(ctx context.Context, token string) ([]any, string) {
	type feedResult struct {
		feed  string
		items []map[string]any
	}
	ch := make(chan feedResult, 2)
	go func() {
		ch <- feedResult{"openai", fetchMiniMaxFeedItems(ctx, minimaxDashboardOpenAIURL, map[string]string{
			"Authorization": "Bearer " + token,
		})}
	}()
	go func() {
		ch <- feedResult{"anthropic", fetchMiniMaxFeedItems(ctx, minimaxDashboardAnthropicURL, map[string]string{
			"x-api-key":         token,
			"anthropic-version": "2023-06-01",
		})}
	}()
	var openai, anthropic []map[string]any
	for range 2 {
		res := <-ch
		if res.feed == "openai" {
			openai = res.items
		} else {
			anthropic = res.items
		}
	}

	static := make([]any, 0, 16)
	present := make(map[string]bool)
	for _, id := range providers.GetProviderModels("minimax") {
		static = append(static, map[string]any{"id": id, "name": id})
		present[id] = true
	}
	if openai == nil && anthropic == nil {
		return static, "MiniMax returned no live models; falling back to static catalog."
	}

	byID := make(map[string]map[string]any)
	for _, item := range append(append([]map[string]any{}, openai...), anthropic...) {
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		if existing, ok := byID[id]; ok {
			if name, _ := item["name"].(string); name != "" && name != id {
				existing["name"] = name
			}
			continue
		}
		byID[id] = item
	}
	// A live entry for a statically known id replaces the static placeholder,
	// so the feed's display_name and stated limits survive; ids only the
	// static catalogue knows (TTS/image) stay untouched.
	for i, item := range static {
		id := item.(map[string]any)["id"].(string)
		if live, ok := byID[id]; ok {
			static[i] = live
			delete(byID, id)
		}
	}
	out := make([]any, 0, len(static)+len(byID))
	out = append(out, static...)
	seen := make(map[string]bool)
	for _, item := range static {
		seen[item.(map[string]any)["id"].(string)] = true
	}
	for _, item := range append(append([]map[string]any{}, openai...), anthropic...) {
		id, _ := item["id"].(string)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, byID[id])
	}
	return out, ""
}

func fetchMiniMaxFeedItems(ctx context.Context, url string, headers map[string]string) []map[string]any {
	status, body, err := validateProbeDo(ctx, http.MethodGet, url, headers, nil)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Name        string `json:"name"`
			ContextLen  int    `json:"context_length"`
			MaxOutput   int    `json:"max_output_tokens"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(payload.Data))
	for _, m := range payload.Data {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = m.Name
		}
		if name == "" {
			name = m.ID
		}
		item := map[string]any{"id": m.ID, "name": name}
		if m.ContextLen > 0 {
			item["contextLength"] = m.ContextLen
		}
		if m.MaxOutput > 0 {
			item["maxOutputTokens"] = m.MaxOutput
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
