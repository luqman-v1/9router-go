package chat

import (
	"context"
	"io"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
)

// ---- OpenAI/Anthropic-compatible nodes ----

// fetchCompatibleNodeModels ports upstream fetchCompatibleModelIds: a custom
// node without configured models is asked directly (`GET <baseUrl>/models`),
// which is how a node can publish models its custom-model rows do not cover.
// The node's own feed is the authoritative source for its windows — the same
// parser the provider feeds use keeps context_length/limit.context, so a custom
// endpoint never budgets against the static family guess when it stated a limit.
func (h *ChatHandler) fetchCompatibleNodeModels(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	apiKey := connData.APIKey
	if apiKey == "" {
		apiKey = connData.AccessToken
	}
	baseURL := strings.TrimSpace(connData.BaseURL)
	if baseURL == "" {
		baseURL, _ = connData.ProviderSpecificData["baseUrl"].(string)
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		// A compatible node keeps its endpoint on the node row, not on every
		// connection: adding a key under a node asks for the credential alone.
		// Without this lookup the catalogue request had no URL to call, so a
		// node that was configured and working never published a live list.
		if _, nodeData, err := h.Repo.GetProviderNodeByID(providerID); err == nil && nodeData != nil {
			baseURL = strings.TrimRight(strings.TrimSpace(nodeData.BaseURL), "/")
		}
	}
	if apiKey == "" || baseURL == "" {
		return nil
	}

	headers := map[string]string{"Content-Type": "application/json"}
	switch {
	case strings.HasPrefix(providerID, "openai-compatible-"):
		headers["Authorization"] = "Bearer " + apiKey
		baseURL = CompatibleNodeModelsURL(baseURL)
	case strings.HasPrefix(providerID, "anthropic-compatible-"):
		baseURL = strings.TrimSuffix(baseURL, "/messages/models")
		if !strings.HasSuffix(baseURL, "/messages") {
			baseURL += "/models"
		} else {
			baseURL = strings.TrimSuffix(baseURL, "/messages") + "/models"
		}
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
		headers["Authorization"] = "Bearer " + apiKey
	default:
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL, nil)
	if err != nil {
		return nil
	}
	for key, value := range handlerutil.WithDefaultUserAgent(headers) {
		req.Header.Set(key, value)
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "compatible node catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		noteAuthFailure(conn.ID, resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseModelsFeedLiveModels(body)
}

// CompatibleNodeModelsURL derives a compatible node's catalogue endpoint from
// the same completed chat route a request uses, so both routes sit on the
// prefix the operator configured. Appending a fixed "/v1/models" instead
// doubled the version in AnyRouter's documented base
// (https://anyrouter.dev/api/v1 became /api/v1/v1/models) while a bare host
// was asked for /models even though its chat route gains /v1 — neither is the
// models route belonging to the chat endpoint beside it.
//
// Exported because the dashboard's "Import from /models" fetch asks the same
// question for the same node, and its answer must agree with the live
// catalogue's.
func CompatibleNodeModelsURL(baseURL string) string {
	completed := ChatCompletionsURL(baseURL)
	if route := strings.TrimSuffix(completed, "/chat/completions"); route != completed {
		return route + "/models"
	}
	// A URL that names its own endpoint is left untouched by
	// ChatCompletionsURL; that endpoint keeps its own /models child, which is
	// what this call did before the derivation existed.
	return strings.TrimRight(completed, "/") + "/models"
}

// ---- Anthropic ----

// anthropicCatalogURL is the live catalog endpoint for the Anthropic provider.
var anthropicCatalogURL = "https://api.anthropic.com/v1/models?limit=1000"

// fetchClaudeLiveCatalog is the OAuth lane of the Anthropic models listing
// (upstream decolua/9router@43bc940e): the Claude Code OAuth token
// (sk-ant-oat) authenticates as a bearer and must carry the oauth-2025-04-20
// beta header; the x-api-key spelling answers 401 for it. Same endpoint, same
// parse, same fail-open to the static registry on any error.
func (h *ChatHandler) fetchClaudeLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	if accessToken == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, anthropicCatalogURL, nil)
	if err != nil {
		log.Warn("models", "claude catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(constants.HeaderUserAgent, constants.DefaultClientUserAgent)

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "claude catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		noteAuthFailure(conn.ID, resp.StatusCode)
		log.Warn("models", "claude catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseAnthropicLiveModels(body)
}

// fetchAnthropicLiveCatalog ports upstream's Anthropic models listing: it calls
// https://api.anthropic.com/v1/models with x-api-key and anthropic-version
// headers, subject to a 10s timeout, and falls back to the static registry on
// any error (empty result).
func (h *ChatHandler) fetchAnthropicLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, apiKey string) []LiveModel {
	if apiKey == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, anthropicCatalogURL, nil)
	if err != nil {
		log.Warn("models", "anthropic catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(constants.HeaderUserAgent, constants.DefaultClientUserAgent)

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "anthropic catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		noteAuthFailure(conn.ID, resp.StatusCode)
		log.Warn("models", "anthropic catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseAnthropicLiveModels(body)
}

// parseAnthropicLiveModels reads the Anthropic /v1/models response, whose model
// entries live under `data` and expose `id`/`name`.
func parseAnthropicLiveModels(body []byte) []LiveModel {
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}

	seen := make(map[string]bool, len(payload.Data))
	out := make([]LiveModel, 0, len(payload.Data))
	for _, entry := range payload.Data {
		id := firstNonEmptyString(entry, "id", "name")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, LiveModel{ID: id})
	}
	return out
}

// fetchQoderLiveCatalog publishes the account's own Qoder model list on
// /v1/models. Upstream's routableQoderModels is built from the same signed
// catalog and keeps enable:false keys, because the IDE hides those keys but
// the chat endpoint still accepts them. The gateway previously only shipped
// static aliases here, so a newly released Qoder model never appeared until
// someone shipped a code update.
func (h *ChatHandler) fetchQoderLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, token string) []LiveModel {
	if token == "" {
		return nil
	}
	psd := connData.ProviderSpecificData
	userID := qoderLivePSDString(psd, "userId", "user_id", "id")
	machineID := qoderLivePSDString(psd, "machineId", "machine_id")

	alias := conn.Provider
	if resolved := providers.ResolveAlias(alias); resolved == "qoder-cn" || resolved == "qoder-team" {
		alias = resolved
	}
	endpoints := executor.QoderEndpointsFor(alias)
	do := qoderLiveDoer()

	if executor.IsQoderPAT(token) {
		jobToken, err := executor.ExchangeQoderJobToken(ctx, do, endpoints.JobTokenExchangeURL, token)
		if err != nil || jobToken == "" {
			return nil
		}
		token = jobToken
		if userID == "" {
			userID = executor.FetchQoderUserID(ctx, do, endpoints.UserInfoURL, token)
		}
	}
	if userID == "" {
		return nil
	}

	modelListURL := endpoints.ModelListURLForToken(token)
	creds := executor.QoderCosyCreds{UserID: userID, AuthToken: token, MachineID: machineID}
	headers, err := executor.BuildQoderCosyHeaders(nil, modelListURL, creds)
	if err != nil {
		return nil
	}
	status, body, err := do(ctx, http.MethodGet, modelListURL, headers, nil)
	if err != nil || status < 200 || status >= 300 {
		noteAuthFailure(conn.ID, status)
		return nil
	}
	var parsed struct {
		Chat []struct {
			Key             string `json:"key"`
			DisplayName     string `json:"display_name"`
			Enable          *bool  `json:"enable"`
			MaxInputTokens  any    `json:"max_input_tokens"`
			MaxOutputTokens any    `json:"max_output_tokens"`
			IsVL            bool   `json:"is_vl"`
			IsReasoning     bool   `json:"is_reasoning"`
		} `json:"chat"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return nil
	}

	seen := make(map[string]bool, len(parsed.Chat)+2)
	out := make([]LiveModel, 0, len(parsed.Chat)+2)
	add := func(id, name string, ctxLen, maxOutput int, vision, reasoning bool) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		if name == "" {
			name = id
		}
		caps := &LiveCapabilities{Vision: vision, ContextWindow: ctxLen, MaxOutput: maxOutput}
		if reasoning {
			caps.ThinkingLevels = []string{"high"}
		}
		out = append(out, LiveModel{
			ID:                  id,
			Name:                name,
			ContextLength:       ctxLen,
			MaxOutput:           maxOutput,
			Capabilities:        caps,
			LimitsAuthoritative: ctxLen > 0 && maxOutput > 0,
		})
	}
	for _, entry := range parsed.Chat {
		if entry.Key == "" {
			continue
		}
		add(entry.Key, entry.DisplayName,
			qoderLiveIntOr(entry.MaxInputTokens, 131072),
			qoderLiveIntOr(entry.MaxOutputTokens, 0),
			entry.IsVL, entry.IsReasoning)
	}
	// Upstream keeps these two aliases routable even when the account's
	// catalog omits them; they are not new models, only stable keys.
	add("smodel", "Sonus", 131072, 0, false, false)
	add("cmodel", "Cantus", 131072, 0, false, false)
	return out
}

func qoderLivePSDString(psd map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := psd[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func qoderLiveIntOr(v any, fallback int) int {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int(n)
		}
	case float32:
		if n > 0 {
			return int(n)
		}
	case int:
		if n > 0 {
			return n
		}
	case int64:
		if n > 0 {
			return int(n)
		}
	}
	return fallback
}

var qoderLiveDoer = func() executor.QoderDoer {
	return func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
		defer cancel()
		var reader io.Reader
		if len(body) > 0 {
			reader = strings.NewReader(string(body))
		}
		req, err := http.NewRequestWithContext(reqCtx, method, rawURL, reader)
		if err != nil {
			return 0, nil, err
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		client := &http.Client{Timeout: liveCatalogFastHTTP}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, data, err
	}
}
