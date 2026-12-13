package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	json "encoding/json/v2"

	"github.com/google/uuid"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// ---- Kiro (AWS CodeWhisperer ListAvailableModels) ----

// kiroFingerprintHeaders mirrors upstream buildKiroFingerprintHeaders: the
// upstream rejects requests whose User-Agent does not look like Kiro IDE.
func kiroFingerprintHeaders(seed, accessToken string) map[string]string {
	sum := sha256.Sum256([]byte(seed))
	machineID := hex.EncodeToString(sum[:])
	userAgent := fmt.Sprintf(
		"aws-sdk-js/%s ua/2.1 os/%s#%s lang/js md/nodejs#%s api/codewhispererruntime#%s m/N,E KiroIDE-%s-%s",
		kiroRuntimeSDKVer, kiroAgentOS, kiroAgentOSVersion, kiroNodeVersion, kiroRuntimeSDKVer, kiroIDEVersion, machineID,
	)
	return map[string]string{
		"User-Agent":                  userAgent,
		"x-amz-user-agent":            fmt.Sprintf("aws-sdk-js/%s KiroIDE-%s-%s", kiroRuntimeSDKVer, kiroIDEVersion, machineID),
		"x-amzn-kiro-agent-mode":      "vibe",
		"x-amzn-codewhisperer-optout": "true",
		"amz-sdk-request":             "attempt=1; max=1",
		"amz-sdk-invocation-id":       uuid.NewString(),
		"Accept":                      "application/json",
		"Authorization":               "Bearer " + accessToken,
	}
}

// kiroRegion returns the region the q.* host is queried in. The ARN's region
// is only used when the host actually serves it; anything else falls back to
// us-east-1, because splicing an unserved region into the hostname makes the
// catalog request NXDOMAIN.
func kiroRegion(profileArn string) string {
	parts := strings.Split(profileArn, ":")
	if len(parts) >= 4 && parts[3] != "" {
		return providers.KiroCatalogRegion(parts[3])
	}
	return kiroDefaultRegion
}

type kiroRawModel struct {
	ModelID        string  `json:"modelId"`
	ModelName      string  `json:"modelName"`
	RateMultiplier float64 `json:"rateMultiplier"`
	Description    string  `json:"description"`
	TokenLimits    struct {
		MaxInputTokens int `json:"maxInputTokens"`
	} `json:"tokenLimits"`
}

func (h *ChatHandler) fetchKiroLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	profileArn, _ := connData.ProviderSpecificData["profileArn"].(string)
	authMethod, _ := connData.ProviderSpecificData["authMethod"].(string)
	seed, _ := connData.ProviderSpecificData["clientId"].(string)
	if seed == "" {
		seed = liveCatalogRefreshToken(conn)
	}
	if seed == "" {
		seed = profileArn
	}
	if seed == "" {
		seed = accessToken
	}
	if seed == "" {
		seed = "kiro-anonymous"
	}

	query := url.Values{"origin": []string{"AI_EDITOR"}}
	// An account-bound credential (API key, IdP, external IdP) must not send a
	// stored profileArn: it belongs to another account, CodeWhisperer answers
	// 400 Invalid profileArn, and the connection silently falls back to the
	// static catalog (upstream decolua/9router#ba2bbd68).
	if arn := strings.TrimSpace(profileArn); arn != "" && providers.KiroSendsProfileArn(authMethod) {
		query.Set("profileArn", arn)
	}
	endpoint := fmt.Sprintf(kiroCatalogBaseURL, kiroRegion(profileArn)) + "/ListAvailableModels?" + query.Encode()

	reqCtx, cancel := context.WithTimeout(ctx, kiroCatalogHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		log.Warn("models", "kiro catalog request failed", "conn", conn.ID, "error", err)
		return nil
	}
	for key, value := range kiroFingerprintHeaders(seed, accessToken) {
		req.Header.Set(key, value)
	}
	// The shared helper the chat and usage paths already use: an API-key or
	// external-IdP credential that announces no TokenType reads as a Builder
	// ID session and gets 400 Invalid profileArn (upstream decolua/9router#ba2bbd68).
	if tokenType := providers.KiroTokenType(authMethod); tokenType != "" {
		req.Header.Set("TokenType", tokenType)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "kiro catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "kiro catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}

	var payload struct {
		Models []kiroRawModel `json:"models"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &payload) != nil {
		log.Warn("models", "kiro catalog parse failed", "conn", conn.ID, "error", err)
		return nil
	}

	var out []LiveModel
	for _, raw := range payload.Models {
		upstreamID := raw.ModelID
		if upstreamID == "" {
			continue
		}
		display := kiroDisplayName(raw.ModelName, upstreamID, raw.RateMultiplier)
		ctxLen := raw.TokenLimits.MaxInputTokens
		if ctxLen <= 0 {
			ctxLen = kiroDefaultContext
		}
		out = append(out, expandKiroVariants(upstreamID, display, ctxLen)...)
	}
	return out
}

func kiroDisplayName(modelName, modelID string, rateMultiplier float64) string {
	base := strings.TrimSpace(modelName)
	if base == "" {
		base = strings.TrimSpace(modelID)
	}
	if base == "" {
		base = "Kiro"
	}
	if rateMultiplier <= 0 || rateMultiplier == 1 {
		return "Kiro " + base
	}
	return fmt.Sprintf("Kiro %s (%.1fx credit)", base, rateMultiplier)
}

// expandKiroVariants builds the synthetic variant set upstream exposes: the
// base model, -thinking, and (except for `auto`) -agentic / -thinking-agentic.
// The suffixes do not exist upstream; the Kiro translator strips them.
func expandKiroVariants(upstreamID, display string, ctxLen int) []LiveModel {
	base := strings.TrimSuffix(upstreamID, "-agentic")
	base = strings.TrimSuffix(base, "-thinking")
	variants := []LiveModel{
		{ID: base, Name: display, ContextLength: ctxLen, Capabilities: &LiveCapabilities{}},
		{ID: base + "-thinking", Name: display + " (Thinking)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Thinking: true}},
	}
	if base != "auto" {
		variants = append(variants,
			LiveModel{ID: base + "-agentic", Name: display + " (Agentic)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Agentic: true}},
			LiveModel{ID: base + "-thinking-agentic", Name: display + " (Thinking + Agentic)", ContextLength: ctxLen, Capabilities: &LiveCapabilities{Thinking: true, Agentic: true}},
		)
	}
	return variants
}

// ---- Grok CLI ----

func grokCLIHeaders(accessToken string, psd map[string]any) map[string]string {
	headers := map[string]string{
		"Authorization":            "Bearer " + accessToken,
		"Accept":                   "application/json",
		"User-Agent":               grokCLIUserAgent,
		"x-xai-token-auth":         "xai-grok-cli",
		"x-grok-client-version":    grokCLIVersion,
		"x-grok-client-identifier": grokCLIIdentifier,
		"x-grok-client-mode":       "headless",
	}
	if psd != nil {
		if email, _ := psd["email"].(string); email != "" {
			headers["x-email"] = email
		}
		userID, _ := psd["userId"].(string)
		if userID == "" {
			userID, _ = psd["principalId"].(string)
		}
		if userID != "" {
			headers["x-userid"] = userID
		}
	}
	return headers
}

func (h *ChatHandler) fetchGrokCLILiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, grokCLICatalogURL, nil)
	if err != nil {
		return nil
	}
	for key, value := range grokCLIHeaders(accessToken, connData.ProviderSpecificData) {
		req.Header.Set(key, value)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		log.Warn("models", "grok-cli catalog fetch failed", "conn", conn.ID, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		log.Warn("models", "grok-cli catalog rejected", "conn", conn.ID, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	return parseGrokCLILiveModels(body)
}

// parseGrokCLILiveModels mirrors upstream parseGrokCliModels: the catalog may
// arrive as an array, {data|models|results: [...]}, or an id → entry object.
func parseGrokCLILiveModels(body []byte) []LiveModel {
	var payload any
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}

	var entries []any
	var keyedEntry string
	switch value := payload.(type) {
	case []any:
		entries = value
	case map[string]any:
		for _, key := range []string{"data", "models", "results"} {
			if nested, ok := value[key]; ok {
				switch typed := nested.(type) {
				case []any:
					entries = typed
				case map[string]any:
					entries, keyedEntry = objectEntries(typed)
				}
				break
			}
		}
		if entries == nil {
			entries, keyedEntry = objectEntries(value)
		}
	}

	seen := make(map[string]bool, len(entries))
	var out []LiveModel
	for _, raw := range entries {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id := firstNonEmptyString(item, "id", "model_id", "modelId", "model", "slug")
		if id == "" {
			id = firstNonEmptyString(item, "name")
		}
		if id == "" {
			id = keyedEntry
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		model := LiveModel{ID: id}
		model.ContextLength = firstPositiveInt(item, "context_length", "contextLength", "context_window", "contextWindow")
		model.MaxOutput = firstPositiveInt(item, "max_output_tokens", "maxOutputTokens")
		if id == grokCLIDefaultModel {
			if model.ContextLength == 0 {
				model.ContextLength = grokCLIDefaultCtxLen
			}
			if model.MaxOutput == 0 {
				model.MaxOutput = grokCLIDefaultMaxOut
			}
		}
		out = append(out, model)
	}
	return out
}

func objectEntries(value map[string]any) ([]any, string) {
	entries := make([]any, 0, len(value))
	onlyKey := ""
	for key, item := range value {
		entries = append(entries, item)
		onlyKey = key
	}
	return entries, onlyKey
}

func firstNonEmptyString(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := item[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstPositiveInt(item map[string]any, keys ...string) int {
	for _, key := range keys {
		switch value := item[key].(type) {
		case float64:
			if value > 0 {
				return int(value)
			}
		case int:
			if value > 0 {
				return value
			}
		}
	}
	return 0
}
