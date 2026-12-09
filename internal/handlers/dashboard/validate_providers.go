package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"strings"

	"9router/proxy/internal/providers"
)

func validateCloudflareAI(ctx context.Context, cfg providers.ProviderConfig, apiKey string, psd map[string]any) validateOutcome {
	accountID := psdStr(psd, "accountId")
	if accountID == "" {
		accountID = os.Getenv("CLOUDFLARE_ACCOUNT_ID")
	}
	if accountID == "" {
		return validateOutcome{supported: true, message: "Missing Account ID"}
	}
	payload, _ := json.Marshal(map[string]any{
		"model":      validateDefaultModel("cloudflare-ai"),
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		"max_tokens": 1,
	})
	url := "https://api.cloudflare.com/client/v4/accounts/" + accountID + "/ai/v1/chat/completions"
	status, _, err := validateProbeDo(ctx, http.MethodPost, url, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	valid := status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusNotFound
	out := validateOutcome{valid: valid, supported: true}
	if !valid {
		out.message = "Invalid API token or Account ID"
	}
	return out
}

// validateSystemOneLane proves a key against a System One lane with the
// cheapest call the protocol offers: one single-token noul evaluation. Both
// v1m and Nace Drex answer exactly this shape, so the body, the auth header
// and the rule that only a 401/403 means an invalid key are shared.
func validateSystemOneLane(ctx context.Context, apiKey, probeURL, probeModel string) validateOutcome {
	payload, _ := json.Marshal(map[string]any{
		"model":     probeModel,
		"state":     "probe",
		"questions": map[string]any{"probe": map[string]string{"type": "noul"}},
	})
	status, _, err := validateProbeDo(ctx, http.MethodPost, probeURL, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	return validateOutcome{
		valid:     status != http.StatusUnauthorized && status != http.StatusForbidden,
		supported: true,
	}
}

func validateV1M(ctx context.Context, apiKey string) validateOutcome {
	return validateSystemOneLane(ctx, apiKey, v1mProbeURL, v1mProbeModel)
}

func validateAzure(ctx context.Context, apiKey string, psd map[string]any) validateOutcome {
	endpoint := strings.TrimSuffix(strings.TrimSpace(psdStr(psd, "azureEndpoint")), "/")
	deployment := psdStr(psd, "deployment")
	if deployment == "" {
		deployment = "gpt-4"
	}
	apiVersion := psdStr(psd, "apiVersion")
	if apiVersion == "" {
		apiVersion = "2024-10-01-preview"
	}
	if endpoint == "" {
		return validateOutcome{supported: true, message: "Invalid API key or Azure configuration"}
	}
	headers := map[string]string{
		"api-key":      apiKey,
		"Content-Type": "application/json",
	}
	if org := psdStr(psd, "organization"); org != "" {
		headers["OpenAI-Organization"] = org
	}
	payload, _ := json.Marshal(map[string]any{
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		"max_tokens": 1,
	})
	url := endpoint + "/openai/deployments/" + deployment + "/chat/completions?api-version=" + apiVersion
	status, _, err := validateProbeDo(ctx, http.MethodPost, url, headers, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	valid := status != http.StatusUnauthorized && status != http.StatusForbidden
	out := validateOutcome{valid: valid, supported: true}
	if !valid {
		out.message = "Invalid API key or Azure configuration"
	}
	return out
}

func validateOpencode(ctx context.Context, cfg providers.ProviderConfig, psd map[string]any, apiKey string) validateOutcome {
	model := "deepseek-v4.1-flash-free"
	if psd != nil {
		if m, ok := psd["defaultModel"].(string); ok && strings.TrimSpace(m) != "" {
			model = strings.TrimSpace(m)
		} else if m, ok := psd["assignedModel"].(string); ok && strings.TrimSpace(m) != "" {
			model = strings.TrimSpace(m)
		}
	}
	model = strings.TrimPrefix(model, "oc/")
	model = strings.TrimPrefix(model, "opencode/")

	payload, _ := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		"stream":     true,
		"max_tokens": 1,
	})
	authKey := apiKey
	if strings.TrimSpace(authKey) == "" {
		authKey = "public"
	}
	sum := sha256.Sum256([]byte(apiKey))
	sessionID := "validate-" + hex.EncodeToString(sum[:])[:16]
	headers := map[string]string{
		"Authorization":      "Bearer " + authKey,
		"x-opencode-client":  "cli",
		"x-opencode-session": sessionID,
		"User-Agent":         "opencode/latest/2.1.4/cli",
		"Content-Type":       "application/json",
	}
	url := strings.TrimSpace(cfg.BaseURL)
	if url == "" {
		url = "https://opencode.ai/inference/openai/v1/chat/completions"
	}
	status, body, err := validateProbeDo(ctx, http.MethodPost, url, headers, payload)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status == http.StatusOK {
		return validateOutcome{valid: true, supported: true}
	}

	errMsg := probeProviderErrorMessage(body, fmt.Sprintf("OpenCode API error (%d)", status))
	return validateOutcome{valid: false, supported: true, message: errMsg}
}

func validateOllamaLocal(ctx context.Context, psd map[string]any) validateOutcome {
	host := strings.TrimSuffix(strings.TrimSpace(psdStr(psd, "baseUrl")), "/")
	if host == "" {
		host = "http://localhost:11434"
	}
	status, _, err := validateProbeDo(ctx, http.MethodGet, host+"/api/tags", nil, nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	out := validateOutcome{valid: status == http.StatusOK, supported: true}
	if !out.valid {
		out.message = "Could not reach Ollama at " + host
	}
	return out
}

// validateXiaomiTokenplanBase maps Token Plan regions to their API base URLs.
var validateXiaomiTokenplanBase = map[string]string{
	"sgp": "https://token-plan-sgp.xiaomimimo.com/v1",
	"cn":  "https://token-plan-cn.xiaomimimo.com/v1",
	"ams": "https://token-plan-ams.xiaomimimo.com/v1",
}

func validateXiaomiTokenplan(ctx context.Context, apiKey string, psd map[string]any) validateOutcome {
	region := psdStr(psd, "region")
	base := validateXiaomiTokenplanBase[region]
	if base == "" {
		base = validateXiaomiTokenplanBase["sgp"]
	}
	status, _, err := validateProbeDo(ctx, http.MethodGet, base+"/models", map[string]string{
		"Authorization": "Bearer " + apiKey,
	}, nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	// /models answers 403 for valid keys without list permission — only 401 is fatal.
	return validateOutcome{valid: status != http.StatusUnauthorized, supported: true}
}
