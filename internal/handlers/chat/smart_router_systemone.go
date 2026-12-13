package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// querySystemOneRouter performs the evaluation call against the router
// model's provider, using the same URL rules as the /v1/systemone lane.
func (h *ChatHandler) querySystemOneRouter(ctx context.Context, targetModel, state string, criteria map[string]any) (*smartChoice, error) {
	modelInfo, err := h.resolveModel(ctx, targetModel)
	if err != nil || modelInfo == nil {
		log.Warn("combo", "smart-router: unrecognized router model", "model", targetModel)
		return nil, fmt.Errorf("unrecognized router model")
	}
	conn, connData, err := h.GetBestConnectionWithContext(ctx, modelInfo.Provider, modelInfo.ConnectionID, nil, modelInfo.Model)
	if err != nil || connData == nil {
		// The default router model rides a NoAuth provider (free OpenCode);
		// it answers with synthetic credentials, like the /v1/systemone lane.
		cfg, known := providers.KnownProviders[modelInfo.Provider]
		if !known || (!cfg.NoAuth && cfg.DefaultAPIKey == "") {
			log.Warn("combo", "smart-router: no credentials for router provider", "provider", modelInfo.Provider)
			return nil, fmt.Errorf("no router credentials")
		}
		connData = &ConnectionData{ProxyPoolID: h.ResolveProviderProxyPoolID(modelInfo.Provider)}
	}
	apiKey := ExtractAPIKey(connData)
	connID := ""
	if conn != nil {
		connID = conn.ID
	}
	if refreshed, _, rErr := h.RefreshOAuthTokenIfExpired(connID, apiKey); rErr == nil && refreshed != "" {
		apiKey = refreshed
	}
	providerCfg, err := h.getProviderConfigCtx(ctx, modelInfo.Provider, connData)
	if err != nil || providerCfg == nil {
		return nil, fmt.Errorf("router provider config: %w", err)
	}
	if apiKey == "" && providerCfg.DefaultAPIKey != "" {
		apiKey = providerCfg.DefaultAPIKey
	}

	question := map[string]any{
		"model": modelInfo.Model,
		"state": state,
		"questions": map[string]any{
			"route": map[string]any{
				"type":         "choice",
				"instructions": "Which of these configured models is the most appropriate for this request?",
				"criteria":     criteria,
			},
		},
	}
	payload, err := json.Marshal(question)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, smartRouterTimeout)
	defer cancel()
	targetURL := systemoneTargetURL(providerCfg, connData.BaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	handlerutil.SetAuthHeader(req, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)
	for k, v := range providerCfg.StaticHeaders {
		if req.Header.Get(k) == "" {
			req.Header.Set(k, v)
		}
	}
	client, clientErr := h.GetClientForConnection(connData)
	if clientErr != nil {
		return nil, clientErr
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Warn("combo", "smart-router: evaluation aborted", "error", err.Error())
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		log.Warn("combo", "smart-router: evaluation failed", "status", resp.StatusCode)
		return nil, fmt.Errorf("router status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return parseSmartRouteAnswer(raw), nil
}

// systemoneTargetURL mirrors the URL rules of the /v1/systemone media lane: a
// connection override or provider SystemoneURL wins, else the chat base URL's
// /chat/completions is swapped for /systemone.
func systemoneTargetURL(cfg *providers.ProviderConfig, connOverride string) string {
	override := strings.TrimSpace(connOverride)
	switch {
	case override != "" && strings.Contains(override, "/chat/completions"):
		return strings.Replace(strings.TrimRight(override, "/"), "/chat/completions", "/systemone", 1)
	case override != "":
		return buildSystemoneURLFromOverride(override, cfg)
	case cfg.SystemoneURL != "":
		return cfg.SystemoneURL
	default:
		base := strings.TrimRight(cfg.BaseURL, "/")
		if strings.Contains(base, "/chat/completions") {
			return strings.Replace(base, "/chat/completions", "/systemone", 1)
		}
		return base + "/systemone"
	}
}

func buildSystemoneURLFromOverride(override string, cfg *providers.ProviderConfig) string {
	if cfg.SystemonePath == "" {
		return strings.TrimRight(override, "/") + "/systemone"
	}
	return strings.TrimRight(override, "/") + cfg.SystemonePath
}
