package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/handlers/media"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

func validateProviderKey(ctx context.Context, provider string, cfg providers.ProviderConfig, apiKey string, psd map[string]any) validateOutcome {
	// A web-cookie provider whose credential is the whole site Cookie header
	// (gemini-web) takes a paste that is often a Cookie-Editor JSON export
	// rather than a header: render it once here so every probe below reads the
	// header form. An empty credential stays empty (gemini-web works
	// anonymously) and an ordinary header passes through. deepseek-web,
	// grok-web, perplexity-web and uc-web are deliberately excluded: their
	// apiKey is a token or a single cookie value (deepseek-web's userToken is
	// even a JSON-wrapped localStorage value), which the JSON-cookie parser
	// must not try to read as an export.
	switch provider {
	case "gemini-web":
		if normalized, err := browsercookies.NormalizeCookieHeaderInput(apiKey); err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		} else if normalized != "" {
			apiKey = normalized
		}
	}
	if cfg.NoAuth {
		// gemini-web is the one NoAuth provider whose credential is optional
		// rather than absent: the site serves an anonymous visitor, and a pasted
		// cookie only raises the set of models the session may be served. So it
		// is still probed when one is supplied — "Check" has to be able to tell
		// a working cookie from a stale one — but an empty credential is not an
		// error and is not probed.
		if provider == "gemini-web" && strings.TrimSpace(apiKey) != "" {
			return validateGeminiWeb(ctx, apiKey)
		}
		if provider == "opencode" || provider == "opencode-go" {
			return validateOpencode(ctx, cfg, psd, apiKey)
		}
		return validateOutcome{valid: true, supported: true}
	}

	switch provider {
	case "opencode", "opencode-go":
		return validateOpencode(ctx, cfg, psd, apiKey)
	case "kimi", "kimi-coding":
		// A Moonshot platform key (any credential that is not an sk-kimi-
		// Kimi Code key) must be proven on the platform, whose models
		// endpoint answers a plain Bearer GET (upstream decolua/9router
		// 107ee2be: the coding endpoint rejects platform keys).
		if providers.IsKimiPlatformAPIKeyShape(apiKey) {
			status, _, err := validateProbeDo(ctx, http.MethodGet,
				providers.KimiPlatformModelsURL,
				map[string]string{"Authorization": "Be" + "arer " + apiKey, "Accept": "application/json"}, nil)
			if err != nil {
				return validateOutcome{supported: true, message: err.Error()}
			}
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				return validateOutcome{supported: true, message: "Invalid API key"}
			}
			if status < 200 || status >= 300 {
				return validateOutcome{supported: true, message: fmt.Sprintf("Moonshot platform error (%d)", status)}
			}
			return validateOutcome{valid: true, supported: true}
		}
		// A Kimi Code key keeps the generic coding-endpoint probe.
		return validateGeneric(ctx, provider, cfg, apiKey)
	case "cloudflare-ai":
		return validateCloudflareAI(ctx, cfg, apiKey, psd)
	case "azure":
		return validateAzure(ctx, apiKey, psd)
	case "ollama-local":
		return validateOllamaLocal(ctx, psd)
	case "gemini":
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			"https://generativelanguage.googleapis.com/v1/models?key="+apiKey, nil, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		return validateOutcome{valid: status == http.StatusOK, supported: true}
	case "xiaomi-tokenplan":
		return validateXiaomiTokenplan(ctx, apiKey, psd)
	case "grok-web":
		return validateGrokWeb(ctx, apiKey)
	case "uc-web":
		valid, message := media.ValidateUcWebCookie(ctx, apiKey)
		return validateOutcome{valid: valid, supported: true, message: message}
	case "perplexity-web":
		return validatePerplexityWeb(ctx, apiKey)
	case "deepseek-web":
		return validateDeepSeekWeb(ctx, apiKey, psd)
	case "gemini-web":
		return validateGeminiWeb(ctx, apiKey)
	case "qoder", "qoder-cn", "qoder-team":
		return validateQoder(ctx, provider, apiKey, psd)
	case "runcrate":
		// Probe the billing/balance endpoint to validate the API key.
		headers := validateAuthHeaders(cfg, apiKey)
		headers["Accept"] = "application/json"
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			"https://www.runcrate.ai/api/v1/billing/balance", headers, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("Runcrate API error (%d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	case "deeprelay":
		// The wallet endpoint proves both the key and the billing:read scope the
		// quota tracker needs, without spending a token on a completion.
		headers := validateAuthHeaders(cfg, apiKey)
		headers["Accept"] = "application/json"
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			deeprelayBalanceURL, headers, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("DeepRelay API error (%d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	case "desearch":
		// Upstream probeDesearchApiKey (decolua/9router 99cbcc8a): the balance
		// endpoint proves the key with a raw Authorization header, no Bearer.
		headers := validateAuthHeaders(cfg, apiKey)
		headers["Accept"] = "application/json"
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			"https://api.desearch.ai/desearch/balance", headers, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("Desearch API error (%d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	case "v1m":
		return validateV1M(ctx, apiKey)
	case "nace":
		return validateSystemOneLane(ctx, apiKey, naceProbeURL, naceProbeModel)
	case "commandcode", "commandcode-go", "commandcode-goat":
		// Command Code uses the same user_... key across the CLI (/alpha/generate)
		// and the documented Provider API. whoami validates the key without
		// spending credits on either lane.
		headers := validateAuthHeaders(cfg, apiKey)
		headers["Accept"] = "application/json"
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			strings.TrimSuffix(commandCodeAPIBase, "/")+"/alpha/whoami?limits=1", headers, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("Command Code API error (%d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	case "bedrock", "bedrock-xai":
		// A signed ListFoundationModels call. The registry's BaseURL carries a
		// {region} placeholder, so the generic probe would dial a literal "{region}"
		// host — this entry signs its own request against the resolved region.
		valid, message := proxy.BedrockProbe(ctx, http.DefaultClient, apiKey, psd)
		return validateOutcome{valid: valid, supported: true, message: message}
	case "nous":
		return validateNous(ctx, apiKey)
	case "fal-ai":
		// Match saved-connection tests: check auth against the model catalog
		// without queueing a paid image generation (upstream 0cf07ccf).
		// fal's auth header is "Key <key>", not the registry's bearer scheme.
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			"https://api.fal.ai/v1/models?limit=1",
			map[string]string{"Authorization": "Key " + apiKey}, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("Unable to verify API key (Fal returned %d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	case "synthetic":
		// /openai/v1/models is public and answers 200 for any Bearer value, so
		// it cannot tell a bad key from a good one; quotas can (upstream
		// registry/synthetic.js validateUrl, wired by 402230ed).
		status, _, err := validateProbeDo(ctx, http.MethodGet,
			"https://api.synthetic.new/v2/quotas",
			map[string]string{"Authorization": "Bearer " + apiKey, "Accept": "application/json"}, nil)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return validateOutcome{supported: true, message: "Invalid API key"}
		}
		if status < 200 || status >= 300 {
			return validateOutcome{supported: true, message: fmt.Sprintf("Unable to verify API key (Synthetic returned %d)", status)}
		}
		return validateOutcome{valid: true, supported: true}
	}

	if isAnthropicProbe(cfg) {
		return validateAnthropicStyle(ctx, provider, cfg, apiKey)
	}
	return validateGeneric(ctx, provider, cfg, apiKey)
}

// isAnthropicProbe reports whether the provider speaks the Anthropic messages
// shape. The registry already carries the full /v1/messages URL, so the probe
// posts to it as-is (upstream's `case "anthropic"` branch).
func isAnthropicProbe(cfg providers.ProviderConfig) bool {
	return cfg.AuthHeader == "x-api-key" || strings.HasSuffix(strings.TrimSuffix(cfg.BaseURL, "/"), "/messages")
}

func validateAnthropicStyle(ctx context.Context, provider string, cfg providers.ProviderConfig, apiKey string) validateOutcome {
	url := strings.TrimSpace(cfg.BaseURL)
	if url == "" {
		return validateOutcome{}
	}
	payload, _ := json.Marshal(map[string]any{
		"model":      validateDefaultModel(provider),
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
	})
	headers := validateAuthHeaders(cfg, apiKey)
	headers["anthropic-version"] = "2023-06-01"
	headers["content-type"] = "application/json"
	// 400/529 still prove the key was accepted; only 401/403 mean bad key.
	status, _, err := validateProbeDo(ctx, http.MethodPost, url, headers, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	return validateOutcome{
		valid:     status != http.StatusUnauthorized && status != http.StatusForbidden,
		supported: true,
	}
}

func validateGeneric(ctx context.Context, provider string, cfg providers.ProviderConfig, apiKey string) validateOutcome {
	if cfg.BaseURL == "" {
		return validateOutcome{}
	}
	headers := validateAuthHeaders(cfg, apiKey)
	headers["Content-Type"] = "application/json"

	status, _, err := validateProbeDo(ctx, http.MethodGet, validateModelsURL(cfg.BaseURL), headers, nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return validateOutcome{supported: true}
	}
	if status >= 200 && status < 300 {
		return validateOutcome{valid: true, supported: true}
	}

	// Ambiguous /models answer (404, 405, 429…) — fall back to a chat probe.
	payload, _ := json.Marshal(map[string]any{
		"model":      validateDefaultModel(provider),
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		"max_tokens": 1,
	})
	status, _, err = validateProbeDo(ctx, http.MethodPost, cfg.BaseURL, headers, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	return validateOutcome{
		valid:     status != http.StatusUnauthorized && status != http.StatusForbidden,
		supported: true,
	}
}

func validateNous(ctx context.Context, apiKey string) validateOutcome {
	payload, _ := json.Marshal(map[string]any{
		"model":      providers.NousValidationModel,
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		"max_tokens": 1,
		"stream":     false,
	})
	headers := map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}
	status, _, err := validateProbeDo(ctx, http.MethodPost, providers.NousChatCompletionsURL, headers, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	valid := providers.IsNousApiKeyAccepted(status)
	out := validateOutcome{valid: valid, supported: true}
	if !valid {
		out.message = providers.GetNousApiKeyValidationError(status)
	}
	return out
}
