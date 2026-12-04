package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

func (h *DashboardHandler) validateProviderNodeConnection(
	w http.ResponseWriter,
	r *http.Request,
	node *models.ProviderNode,
	nodeData *db.ProviderNodeData,
	apiKey string,
	psd map[string]any,
) {
	ctx := r.Context()
	baseURL := ""
	if nodeData != nil {
		baseURL = strings.TrimSpace(nodeData.BaseURL)
	}
	if baseURL == "" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     false,
			"supported": true,
			"error":     "Missing base URL for provider node",
		})
		return
	}

	nodeType := ""
	if node != nil && node.Type != nil {
		nodeType = *node.Type
	}

	// 1. Custom Embedding
	if strings.HasPrefix(node.ID, "custom-embedding-") || nodeType == "custom-embedding" {
		base := strings.TrimSuffix(baseURL, "/")
		status, _, err := validateProbeDo(ctx, http.MethodGet, base+"/models", map[string]string{
			"Authorization": "Bearer " + apiKey,
		}, nil)
		if err == nil && status == http.StatusOK {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"valid": true, "supported": true, "error": nil})
			return
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"valid": false, "supported": true, "error": "Invalid API key"})
			return
		}
		embedPayload, _ := json.Marshal(map[string]any{"model": "test", "input": "ping"})
		eStatus, _, eErr := validateProbeDo(ctx, http.MethodPost, base+"/embeddings", map[string]string{
			"Authorization": "Bearer " + apiKey,
			"Content-Type":  "application/json",
		}, embedPayload)
		if eErr != nil {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"valid":     false,
				"supported": true,
				"error":     validateNodeNetworkMessage(eErr),
			})
			return
		}
		isValid := eStatus != http.StatusUnauthorized && eStatus != http.StatusForbidden
		errMsg := ""
		if !isValid {
			errMsg = "Invalid API key"
		}
		var errVal any
		if !isValid {
			errVal = errMsg
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     isValid,
			"supported": true,
			"error":     errVal,
		})
		return
	}

	// 2. Anthropic Compatible
	if strings.HasPrefix(node.ID, "anthropic-compatible-") || nodeType == "anthropic-compatible" {
		base := strings.TrimSuffix(strings.TrimSuffix(baseURL, "/"), "/messages")
		model := AnthropicValidationModel
		if psd != nil {
			if m, ok := psd["assignedModel"].(string); ok && strings.TrimSpace(m) != "" {
				model = strings.TrimSpace(m)
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
		})
		status, _, err := validateProbeDo(ctx, http.MethodPost, base+"/v1/messages", map[string]string{
			"x-api-key":         apiKey,
			"anthropic-version": "2023-06-01",
			"Authorization":     "Bearer " + apiKey,
			"Content-Type":      "application/json",
		}, payload)
		if err == nil {
			isValid := status != http.StatusUnauthorized && status != http.StatusForbidden
			var errVal any
			if !isValid {
				errVal = "Invalid API key"
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"valid":     isValid,
				"supported": true,
				"error":     errVal,
			})
			return
		}
		// Fallback: try /models
		mStatus, _, mErr := validateProbeDo(ctx, http.MethodGet, base+"/models", map[string]string{
			"x-api-key":         apiKey,
			"anthropic-version": "2023-06-01",
			"Authorization":     "Bearer " + apiKey,
		}, nil)
		if mErr != nil {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"valid":     false,
				"supported": true,
				"error":     validateNodeNetworkMessage(err),
			})
			return
		}
		isValid := mStatus == http.StatusOK
		var errVal any
		if !isValid {
			errVal = "Invalid API key"
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     isValid,
			"supported": true,
			"error":     errVal,
		})
		return
	}

	// 3. OpenAI Compatible (Default)
	base := strings.TrimSuffix(baseURL, "/")
	status, body, err := validateProbeDo(ctx, http.MethodGet, chat.CompatibleNodeModelsURL(base), map[string]string{
		"Authorization": "Bearer " + apiKey,
	}, nil)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     false,
			"supported": true,
			"error":     validateNodeNetworkMessage(err),
		})
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     false,
			"supported": true,
			"error":     "Invalid API key",
		})
		return
	}

	// Many compatible endpoints (LiteLLM, vLLM, public proxies) expose GET /models
	// without authentication. Probe /chat/completions to verify auth actually succeeds.
	model := "gpt-4o-mini"
	if psd != nil {
		if m, ok := psd["assignedModel"].(string); ok && strings.TrimSpace(m) != "" {
			model = strings.TrimSpace(m)
		}
	}
	if model == "gpt-4o-mini" && len(body) > 0 {
		var modelsRes struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &modelsRes) == nil && len(modelsRes.Data) > 0 && modelsRes.Data[0].ID != "" {
			model = modelsRes.Data[0].ID
		}
	}
	chatPayload, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
	})
	chatStatus, _, chatErr := validateProbeDo(ctx, http.MethodPost, chat.ChatCompletionsURL(base), map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}, chatPayload)
	if chatErr == nil && (chatStatus == http.StatusUnauthorized || chatStatus == http.StatusForbidden) {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"valid":     false,
			"supported": true,
			"error":     "Invalid API key",
		})
		return
	}

	isValid := status == http.StatusOK
	var errVal any
	if !isValid {
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			errVal = fmt.Sprintf("Unexpected status (%d)", status)
		} else {
			errVal = "Invalid API key"
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"valid":     isValid,
		"supported": true,
		"error":     errVal,
	})
}
