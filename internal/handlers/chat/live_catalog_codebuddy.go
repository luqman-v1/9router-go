package chat

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"os"
	"strings"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// CodeBuddy live product-config catalogue (upstream decolua/9router da8c56684,
// open-sse/services/codebuddyModels.js): the gateway's /v3/config payload is
// the authoritative catalog and publishes every model's maxInputTokens /
// maxOutputTokens per account, so the static caps snapshot (caps_tables.go
// codebuddy-cn, captured 2026-09-30) drifts whenever CodeBuddy updates a
// model. The refresh overlay publishes the feed's own numbers through
// RegisterLiveProviderTokenLimits; a failed fetch keeps the snapshot.
const codebuddyConfigPath = "/v3/config"

// codebuddyUnavailableModels are ids the chat endpoint rejects with 11102 even
// though product-config still lists them (upstream UNAVAILABLE_MODEL_IDS).
var codebuddyUnavailableModels = map[string]bool{
	"glm-5.0": true, "glm-4.7": true, "hy4-preview-x": true,
}

// kimi-k2.8-preview publishes supportedLengths [300000, 1000000] and defaults
// to 300000; the executor never opts into 1M (same rule as the static row in
// caps_tables.go). Budgeting 1M would plan against a window the model does
// not actually serve.
var codebuddyEffectiveContext = map[string]int{
	"kimi-k2.8-preview": 300000,
}

// codebuddyCatalogProvider normalizes a provider id (or its alias) to the
// codebuddy lane it names, or "" when it is not one.
func codebuddyCatalogProvider(providerID string) string {
	switch p := providers.ResolveAlias(strings.ToLower(strings.TrimSpace(providerID))); p {
	case "codebuddy-cn", "codebuddy-intl":
		return p
	}
	return ""
}

// codebuddyConfigURL is the product-config endpoint of the lane, overridable
// per environment so tests can point it at a stub (the env wins over the
// production constant; unset in production).
func codebuddyConfigURL(provider string) string {
	switch provider {
	case "codebuddy-cn":
		if v := os.Getenv("CODEBUDDY_CN_CONFIG_URL"); v != "" {
			return v
		}
		return "https://copilot.tencent.com" + codebuddyConfigPath
	case "codebuddy-intl":
		if v := os.Getenv("CODEBUDDY_INTL_CONFIG_URL"); v != "" {
			return v
		}
		return "https://www.codebuddy.ai" + codebuddyConfigPath
	}
	return ""
}

// fetchCodebuddyLiveCatalog fetches the lane's product-config payload with the
// connection's credentials and returns the chat models the feed lists, each
// carrying the provider's own limits (LimitsAuthoritative), so the overlay
// outranks the static snapshot. Nil on any failure — the caller then keeps
// whatever the previous pass published, or the static table.
func (h *ChatHandler) fetchCodebuddyLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	provider := codebuddyCatalogProvider(providerID)
	configURL := codebuddyConfigURL(provider)
	if conn == nil || connData == nil || configURL == "" {
		return nil
	}
	token := connData.AccessToken
	if token == "" {
		token = connData.APIKey
	}
	if token == "" {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, configURL, nil)
	if err != nil {
		return nil
	}
	// Channel identity upstream sends on every config request
	// (codebuddyModels.js PROVIDER_CONFIG headers).
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("x-codebuddy-request", "1")
	if provider == "codebuddy-cn" {
		req.Header.Set("User-Agent", "CLI/2.108.1 CodeBuddy/2.108.1")
		req.Header.Set("X-IDE-Type", "CLI")
		req.Header.Set("X-IDE-Name", "CLI")
	} else {
		req.Header.Set("User-Agent", "IDE/2.108.1 CodeBuddy/2.108.1")
		req.Header.Set("X-IDE-Type", "IDE")
		req.Header.Set("X-IDE-Name", "IDE")
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("live-catalog", "codebuddy config fetch failed", "provider", providerID, "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		noteAuthFailure(conn.ID, resp.StatusCode)
		log.Warn("live-catalog", "codebuddy config fetch rejected", "provider", providerID, "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseCodebuddyProductConfig(raw)
}

// parseCodebuddyProductConfig reads data.models (or models) from the
// product-config payload and maps the entries upstream's
// normalizeCodeBuddyModel maps, keeping only chat models: media surfaces
// publish no token limits, "default" is not a model, and ids the chat
// endpoint rejects stay out.
func parseCodebuddyProductConfig(raw []byte) []LiveModel {
	var envelope struct {
		Data struct {
			Models []codebuddyConfigModel `json:"models"`
		} `json:"data"`
		Models []codebuddyConfigModel `json:"models"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	rows := envelope.Data.Models
	if len(rows) == 0 {
		rows = envelope.Models
	}
	out := make([]LiveModel, 0, len(rows))
	for _, m := range rows {
		if m.ID == "" || m.ID == "default" || codebuddyUnavailableModels[m.ID] {
			continue
		}
		if !m.SupportsToolCall || m.MaxInputTokens <= 0 || m.MaxOutputTokens <= 0 {
			continue
		}
		window := m.MaxInputTokens
		if v, ok := codebuddyEffectiveContext[m.ID]; ok {
			window = v
		}
		caps := &LiveCapabilities{
			Vision:        m.SupportsImages,
			Thinking:      m.SupportsReasoning,
			ContextWindow: window,
			MaxOutput:     m.MaxOutputTokens,
		}
		if m.SupportsReasoning {
			canDisable := !m.OnlyReasoning
			if m.Reasoning.CanDisableThinking != nil {
				canDisable = *m.Reasoning.CanDisableThinking
			}
			caps.ThinkingCanDisable = canDisable
			for _, effort := range m.Reasoning.SupportedEfforts {
				if strings.TrimSpace(effort) != "" {
					caps.ThinkingLevels = append(caps.ThinkingLevels, effort)
				}
			}
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, LiveModel{
			ID:                  m.ID,
			Name:                name,
			ContextLength:       window,
			MaxOutput:           m.MaxOutputTokens,
			Capabilities:        caps,
			LimitsAuthoritative: true,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type codebuddyConfigModel struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	SupportsToolCall  bool   `json:"supportsToolCall"`
	SupportsImages    bool   `json:"supportsImages"`
	SupportsReasoning bool   `json:"supportsReasoning"`
	OnlyReasoning     bool   `json:"onlyReasoning"`
	MaxInputTokens    int    `json:"maxInputTokens"`
	MaxOutputTokens   int    `json:"maxOutputTokens"`
	Reasoning         struct {
		CanDisableThinking *bool    `json:"canDisableThinking"`
		SupportedEfforts   []string `json:"supportedEfforts"`
	} `json:"reasoning"`
}
