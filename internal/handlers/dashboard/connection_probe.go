package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/oauth"
)

// HandleTestConnection handles POST /api/providers/{id}/test and
// POST /api/connections/{id}/test.
//
// It runs the provider probe for one connection, persists the outcome
// (testStatus/lastError/lastErrorAt, refreshed OAuth tokens) and answers
// {valid, error, refreshed} like upstream's route handler.
func (h *DashboardHandler) HandleTestConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}
	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		handlerutil.WriteJSON(w, http.StatusNotFound, map[string]any{
			"valid": false,
			"error": "Connection not found",
		})
		return
	}

	raw, _ := decodeConnectionData(conn.Data)
	if raw == nil {
		raw = map[string]any{}
	}
	data := parseConnectionProbeData(raw)

	out := h.testSingleConnection(r.Context(), conn, data, raw)
	h.persistProbeResult(r.Context(), conn, raw, out)

	payload := map[string]any{
		"valid":     out.valid,
		"error":     nil,
		"refreshed": out.refreshed,
	}
	if out.message != "" {
		payload["error"] = out.message
	}
	handlerutil.WriteJSON(w, http.StatusOK, payload)
}

// parseConnectionProbeData decodes the connection blob, keeping the nested
// providerSpecificData map intact while flattening legacy top-level fields.
func parseConnectionProbeData(raw map[string]any) connectionProbeData {
	var data connectionProbeData
	if encoded, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(encoded, &data)
	}
	if data.ProviderSpecificData == nil {
		if psd, ok := raw["providerSpecificData"].(map[string]any); ok {
			data.ProviderSpecificData = psd
		}
	}
	return data
}

// testSingleConnection mirrors testSingleConnection(id): resolve the proxy,
// pre-check it, then run the api-key or OAuth probe.
func (h *DashboardHandler) testSingleConnection(ctx context.Context, conn *models.ProviderConnection, data connectionProbeData, raw map[string]any) probeOutcome {
	if conn != nil && providers.IsLocalByDesign(conn.Provider) {
		ctx = proxy.WithAllowLoopback(ctx)
	}
	if data.AllowPrivateNetworking {
		ctx = proxy.WithAllowPrivateNetworking(ctx)
	}
	client, proxyURL, borrowedProxy := h.probeHTTPClient(conn.Provider, data, raw)
	var borrowedProxyErr error
	if proxyURL != "" {
		if err := probeProxyURL(ctx, proxyURL); err != nil {
			if !borrowedProxy {
				// An explicitly configured proxy keeps its hard fail: the
				// operator pinned that egress, so a dead one must surface.
				return probeOutcome{message: err.Error()}
			}
			// A borrowed proxy that fails its pre-check falls back to
			// direct (9router-pro pro.5): the pool is a convenience for the
			// test, never a binding on the connection, so a down pool must
			// not mark the connection broken. The failure still rides along
			// so the operator learns the probe left the host's own IP.
			client, borrowedProxyErr = nil, err
		}
	}

	var out probeOutcome
	if conn.AuthType == "apikey" || conn.AuthType == "cookie" || conn.AuthType == "compatible" || conn.AuthType == "none" || (conn != nil && providers.KnownProviders[providers.ResolveAlias(conn.Provider)].NoAuth) {
		out = h.probeAPIKeyConnection(ctx, conn, data, raw, client)
	} else {
		out = h.probeOAuthConnection(ctx, conn, data, client)
	}
	if out.valid && borrowedProxyErr != nil {
		out.message += borrowedProxyErr.Error() + borrowedProxyWarning
	}
	return out
}

// borrowedProxyWarning suffixes a successful probe that ran direct because
// the borrowed pool failed its pre-check.
const borrowedProxyWarning = " (tested directly without a proxy)"

// probeHTTPClient resolves the connection's proxy the way the chat pipeline
// does (proxy pool first, then the legacy per-connection proxy fields) and
// returns the client a probe should dial with plus the proxy URL when it is a
// plain HTTP proxy worth pre-checking. The third value reports the proxy was
// borrowed from an active pool rather than configured on the connection.
//
// A relay pool (vercel/cloudflare/deno) is not dialed as an HTTP proxy, so it
// gets a client that points at the relay host and carries the provider in
// x-relay-target/x-relay-path — the same contract the chat pipeline uses. It
// previously returned nil here, which made every "Test Connection" on a
// relayed connection run straight at the provider from the host's own IP.
//
// A connection with no proxy of its own borrows one from the active standard
// pools when it is tested (9router-pro pro.5), so the probe proves the egress
// production traffic will actually use instead of the host's own IP.
func (h *DashboardHandler) probeHTTPClient(provider string, data connectionProbeData, raw map[string]any) (*http.Client, string, bool) {
	poolID := psdStr(data.ProviderSpecificData, "proxyPoolId")
	if poolID == "" {
		poolID = psdStr(raw, "proxyPoolId")
	}

	var proxyURLStr string
	edgeRelay := false
	if poolID != "" {
		if pool, err := h.Repo.GetProxyPool(poolID); err == nil && pool != nil && pool.IsActive {
			proxyURLStr = pool.NextURL()
			edgeRelay = pool.IsEdgeRelay()
		}
	}
	if proxyURLStr == "" {
		enabled := data.ConnectionProxyEnabled
		target := data.ConnectionProxyURL
		if !enabled && data.ProviderSpecificData != nil {
			if en, ok := data.ProviderSpecificData["connectionProxyEnabled"].(bool); ok {
				enabled = en
			}
			if u, ok := data.ProviderSpecificData["connectionProxyUrl"].(string); ok {
				target = u
			}
		}
		if enabled && target != "" {
			proxyURLStr = target
		}
	}
	if proxyURLStr == "" {
		if poolURL := borrowedProbePoolURL(h.Repo, provider); poolURL != "" {
			return newProbeProxyClient(poolURL), poolURL, true
		}
		return nil, "", false
	}
	if edgeRelay {
		return newProbeRelayClient(proxyURLStr, probeUpstreamURL(data, raw)), "", false
	}

	if _, err := url.Parse(proxyURLStr); err != nil {
		return nil, "", false
	}
	return newProbeProxyClient(proxyURLStr), proxyURLStr, false
}

// newProbeProxyClient builds the client a probe dials a plain HTTP (or SOCKS)
// proxy through.
func newProbeProxyClient(proxyURLStr string) *http.Client {
	return &http.Client{
		Transport: proxy.NewSafeTransportForProxy(proxyURLStr),
		Timeout:   connectionProbeTimeout,
	}
}

// borrowedProbePoolURL picks the proxy a connection test with no proxy of its
// own borrows from the active pools (9router-pro pro.5).
//
// Edge-relay pools are skipped: a relay answers ordinary HTTPS requests
// instead of CONNECT tunnels, so it cannot serve a provider probe.
// Local-by-design providers are skipped too — their probe targets the
// operator's own machine, which an external egress must never reach.
func borrowedProbePoolURL(repo *db.Repo, provider string) string {
	if repo == nil || providers.IsLocalByDesign(provider) {
		return ""
	}
	for _, id := range repo.ActivePoolIDs() {
		pool, err := repo.GetProxyPool(id)
		if err != nil || pool == nil || pool.IsEdgeRelay() {
			continue
		}
		if u := pool.NextURL(); u != "" {
			return u
		}
	}
	return ""
}

// probeUpstreamURL is the provider endpoint a probe should be aimed at, from
// whichever field the connection carries. Empty means the provider's registry
// default is in play and the probe's own URL stands.
func probeUpstreamURL(data connectionProbeData, raw map[string]any) string {
	for _, key := range []string{"baseUrl", "baseURL"} {
		if v := psdStr(data.ProviderSpecificData, key); v != "" {
			return v
		}
		if v := psdStr(raw, key); v != "" {
			return v
		}
	}
	if data.ConnectionProxyURL != "" {
		return data.ConnectionProxyURL
	}
	return ""
}

// probeProxyURL pre-checks a proxy before probing through it (upstream runs
// testProxyUrl and marks the connection broken when the proxy itself is down).
//
// proxyPrecheckURLEnv names the environment override for the target URL:
// PROXY_PRECHECK_URL points the check at a local stand-in the way
// ONBOARD_RETRY_DELAY_MS shortens the onboarding delay, keeping the pre-check
// deterministic in tests without a network stub in production.
const proxyPrecheckURLEnv = "PROXY_PRECHECK_URL"

func probeProxyURL(ctx context.Context, proxyURLStr string) error {
	if _, err := url.Parse(proxyURLStr); err != nil {
		return fmt.Errorf("invalid proxy URL format")
	}
	ctx, cancel := context.WithTimeout(ctx, connectionProxyProbeTimeout)
	defer cancel()

	target := "https://www.google.com/generate_204"
	if override := strings.TrimSpace(os.Getenv(proxyPrecheckURLEnv)); override != "" {
		target = override
	}

	tr := proxy.NewSafeTransportForProxy(proxyURLStr)
	client := &http.Client{
		Transport: tr,
		Timeout:   connectionProxyProbeTimeout,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Proxy test failed: %s", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Proxy test failed with status %d", resp.StatusCode)
	}
	return nil
}

// probeAPIKeyConnection ports testApiKeyConnection: compatible nodes plus the
// provider-specific api-key probes. Providers in the registry are delegated to
// validateProviderKey (the shared probe matrix) with the connection's client.
func (h *DashboardHandler) probeAPIKeyConnection(ctx context.Context, conn *models.ProviderConnection, data connectionProbeData, raw map[string]any, client *http.Client) probeOutcome {
	if conn.AuthType == "compatible" || strings.HasPrefix(conn.Provider, "openai-compatible-") || strings.HasPrefix(conn.Provider, "anthropic-compatible-") {
		return h.probeCompatibleConnection(ctx, conn, data, raw, client)
	}
	if psdStr(data.ProviderSpecificData, "baseUrl") != "" || psdStr(raw, "baseUrl") != "" || psdStr(raw, "baseURL") != "" {
		return h.probeCompatibleConnection(ctx, conn, data, raw, client)
	}
	if h.Repo != nil {
		if node, _, err := h.Repo.GetProviderNodeByID(conn.Provider); err == nil && node != nil {
			return h.probeCompatibleConnection(ctx, conn, data, raw, client)
		}
	}

	provider := providers.ResolveAlias(conn.Provider)
	cfg, known := providers.KnownProviders[provider]
	if !known {
		if _, ok := oauthProbeConfigs[provider]; ok {
			return h.probeOAuthConnection(ctx, conn, data, client)
		}
		return probeOutcome{message: "Provider test not supported"}
	}

	ctx = withProbeClient(ctx, client)
	psd := data.ProviderSpecificData
	if psd == nil {
		psd = make(map[string]any)
	}
	if data.DefaultModel != "" && psd["defaultModel"] == nil {
		psd["defaultModel"] = data.DefaultModel
	}
	out := validateProviderKey(ctx, provider, cfg, data.APIKey, psd)
	if !out.supported {
		return probeOutcome{message: "Provider test not supported"}
	}
	if out.valid {
		return probeOutcome{valid: true}
	}
	message := out.message
	if message == "" {
		message = "Invalid API key"
	}
	return probeOutcome{message: message}
}

// probeCompatibleConnection ports the compatible branches of
// testApiKeyConnection: GET <base>/models for OpenAI-compatible nodes and a
// minimal POST <base>/v1/messages for Anthropic-compatible nodes (400/529 still
// prove the key was accepted).
func (h *DashboardHandler) probeCompatibleConnection(ctx context.Context, conn *models.ProviderConnection, data connectionProbeData, raw map[string]any, client *http.Client) probeOutcome {
	base := psdStr(data.ProviderSpecificData, "baseUrl")
	if base == "" {
		base = psdStr(raw, "baseUrl")
	}
	if base == "" {
		if _, nodeData, err := h.Repo.GetProviderNodeByID(conn.Provider); err == nil && nodeData != nil {
			base = strings.TrimSpace(nodeData.BaseURL)
		}
	}
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		return probeOutcome{message: "Missing base URL"}
	}

	if strings.HasPrefix(conn.Provider, "anthropic-compatible-") {
		base = strings.TrimSuffix(base, "/messages")
		model := data.DefaultModel
		if model == "" {
			model = psdStr(data.ProviderSpecificData, "assignedModel")
		}
		if model == "" {
			model = AnthropicValidationModel
		}
		body, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		})
		status, _, err := connectionProbeDo(ctx, client, http.MethodPost, anthropicProbeMessagesURL(base), map[string]string{
			"x-api-key":         data.APIKey,
			"anthropic-version": "2023-06-01",
			"content-type":      "application/json",
			"Authorization":     "Bearer " + data.APIKey,
		}, body)
		if err != nil {
			return probeOutcome{message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return probeOutcome{message: "Invalid API key or base URL"}
		}
		return probeOutcome{valid: true}
	}
	status, _, err := connectionProbeDo(ctx, client, http.MethodGet, chat.CompatibleNodeModelsURL(base), map[string]string{
		"Authorization": "Bearer " + data.APIKey,
	}, nil)
	if err != nil {
		return probeOutcome{message: err.Error()}
	}
	if status < 200 || status >= 300 {
		return probeOutcome{message: "Invalid API key or base URL"}
	}
	return probeOutcome{valid: true}
}

// anthropicProbeMessagesURL derives the Messages endpoint from a compatible
// node's base URL. Upstream always appends "/v1/messages", which doubles the
// version segment for the "/v1" bases this dashboard stores (its own node modal
// default is https://api.anthropic.com/v1), so bases already ending in /v1 get
// just "/messages".
func anthropicProbeMessagesURL(base string) string {
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

// probeProviderErrorMessage ports parseProviderErrorMessage.
func probeProviderErrorMessage(body []byte, fallback string) string {
	if len(body) == 0 {
		return fallback
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err == nil {
		if errObj, ok := parsed["error"].(map[string]any); ok {
			if message, ok := errObj["message"].(string); ok && strings.TrimSpace(message) != "" {
				return strings.TrimSpace(message)
			}
		}
		if message, ok := parsed["message"].(string); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
		if message, ok := parsed["error"].(string); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
		return providers.RedactAppealURLs(trimmed)
	}
	return fallback
}

// persistProbeResult writes the probe outcome back to the connection row:
// testStatus, lastError/lastErrorAt and any refreshed credentials.
func (h *DashboardHandler) persistProbeResult(ctx context.Context, conn *models.ProviderConnection, raw map[string]any, out probeOutcome) {
	if out.valid {
		raw["testStatus"] = "active"
		if out.message != "" {
			// Soft success (e.g. grok-cli 402): keep the connection active and
			// surface the message as a warning, like upstream.
			raw["lastError"] = out.message
			raw["lastErrorAt"] = time.Now().UTC().Format(time.RFC3339)
		} else {
			raw["lastError"] = nil
			raw["lastErrorAt"] = nil
		}
		// A successful test connection proves the account is usable again, so
		// drop the account-ban failure streak: the next ban starts from the
		// base cooldown rather than climbing the ladder.
		if conn != nil {
			if clearErr := h.Repo.ClearConnectionAccountBanLock(conn.ID); clearErr != nil {
				log.Warn("dashboard", "account ban clear failed", "conn", conn.ID, "error", clearErr)
			}
		}
		if conn != nil && conn.Provider == "codex" {
			chat.ClearCodexQuotaBlock(conn.ID)
		}
	} else if out.message == "Provider test not supported" {
		// Do not mark connection as broken in DB when probe is unsupported
		if curStatus, _ := raw["testStatus"].(string); curStatus == "" || curStatus == "error" {
			raw["testStatus"] = "active"
		}
		if curErr, _ := raw["lastError"].(string); curErr == "Provider test not supported" {
			raw["lastError"] = nil
			raw["lastErrorAt"] = nil
		}
	} else {
		raw["testStatus"] = "error"
		raw["lastError"] = out.message
		raw["lastErrorAt"] = time.Now().UTC().Format(time.RFC3339)
		if out.appealURL != "" {
			psd, ok := raw["providerSpecificData"].(map[string]any)
			if !ok {
				psd = make(map[string]any)
				raw["providerSpecificData"] = psd
			}
			psd["verificationUrl"] = out.appealURL
		}
		raw["lastErrorAt"] = time.Now().UTC().Format(time.RFC3339)
	}

	if out.refreshed && out.tokens != nil {
		if out.tokens.AccessToken != "" {
			prevAccess, _ := raw["accessToken"].(string)
			oauth.SyncMirroredAPIKey(raw, conn.Provider, prevAccess, out.tokens.AccessToken)
			raw["accessToken"] = out.tokens.AccessToken
		}
		if out.tokens.RefreshToken != "" {
			raw["refreshToken"] = out.tokens.RefreshToken
		}
		if out.tokens.ProjectID != "" {
			raw["projectId"] = out.tokens.ProjectID
		}
		if out.tokens.APIKey != "" {
			raw["apiKey"] = out.tokens.APIKey
		}
		if out.tokens.ExpiresIn > 0 {
			raw["expiresIn"] = out.tokens.ExpiresIn
			raw["expiresAt"] = time.Now().Add(time.Duration(out.tokens.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
		}
	}

	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	_ = h.Repo.UpdateConnectionData(ctx, conn.ID, string(encoded))

	if conn != nil {
		// Issue #2679: a probe run is a verification of the credential, so
		// stamp lastChecked for the expiration summary. Best-effort
		// bookkeeping — a stamp failure must not fail the probe response.
		_ = h.Repo.UpdateConnectionExpiry(ctx, conn.ID, db.ConnectionExpiryUpdate{StampCheck: true})
	}
}
