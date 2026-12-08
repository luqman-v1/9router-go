package dashboard

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"9router/proxy/internal/customjson"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

// HandleValidateProviderNode handles POST /api/provider-nodes/validate.
// Ports upstream src/app/api/provider-nodes/validate/route.js: probes an
// OpenAI-compatible / Anthropic-compatible base URL with the supplied key and
// answers {valid, error, method, dimensions} so the dashboard Check button can
// show a badge without persisting the key.
func (h *DashboardHandler) HandleValidateProviderNode(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		BaseURL    string         `json:"baseUrl"`
		APIKey     string         `json:"apiKey"`
		Type       string         `json:"type"`
		ModelID    string         `json:"modelId"`
		APIType    string         `json:"apiType"`
		CustomJSON jsontext.Value `json:"customJson"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	baseURL := strings.TrimSpace(req.BaseURL)
	apiKey := strings.TrimSpace(req.APIKey)
	customNoAuth := req.APIType == customjson.APIType && rawAuthType(req.CustomJSON) == customjson.AuthNone
	if baseURL == "" || (apiKey == "" && !customNoAuth) {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "Base URL and API key required"})
		return
	}
	if !isValidHTTPURL(baseURL) {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "Invalid URL format"})
		return
	}

	// Cloud metadata is refused for every caller, including loopback. The
	// local-caller bypass exists so a self-hosted provider (ollama-local on
	// 127.0.0.1:11434) stays reachable from the dashboard on the same machine;
	// it is not a licence to dial the metadata service, which answers with
	// instance credentials. Checked before the bypass so there is one rule to
	// read rather than an exception inside an exception.
	if handlerutil.IsCloudMetadataURL(r.Context(), baseURL) {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "URL not allowed"})
		return
	}

	// SSRF guard for remote callers; loopback peers keep self-hosted nodes
	// (e.g. ollama-local) reachable, mirroring upstream isLocalRequest. The
	// guard is skipped when the operator has private networking on (the
	// default) — a LAN/self-hosted endpoint is a normal upstream then, and this
	// write gate is the only check it passes. The dial-time socket guard is
	// inactive while the switch is on, so it re-checks nothing here.
	if !nodeRequestIsLocal(r) && !proxy.IsPrivateNetworkingAllowed() {
		if err := handlerutil.AssertPublicURL(baseURL); err != nil {
			writeNodeValidation(w, map[string]any{"valid": false, "error": "URL not allowed"})
			return
		}
	}

	ctx := r.Context()
	if req.APIType == customjson.APIType {
		writeNodeValidation(w, probeCustomJSON(ctx, nil, baseURL, req.CustomJSON, apiKey, strings.TrimSpace(req.ModelID)))
		return
	}
	switch strings.TrimSpace(req.Type) {
	case "custom-embedding":
		validateCustomEmbeddingNode(w, ctx, baseURL, apiKey, strings.TrimSpace(req.ModelID))
	case "anthropic-compatible":
		validateAnthropicCompatibleNode(w, ctx, baseURL, apiKey, strings.TrimSpace(req.ModelID))
	default:
		validateOpenAICompatibleNode(w, ctx, baseURL, apiKey, strings.TrimSpace(req.ModelID))
	}
}

// writeNodeValidation writes a {valid, ...} validation outcome (HTTP 200 for
// every completed probe, matching the shape the dashboard Check button renders).
func writeNodeValidation(w http.ResponseWriter, payload map[string]any) {
	handlerutil.WriteJSON(w, http.StatusOK, payload)
}

// validateOpenAICompatibleNode probes GET {base}/models, falling back to a
// minimal chat request when the model endpoint is absent.
func validateOpenAICompatibleNode(w http.ResponseWriter, ctx context.Context, baseURL, apiKey, modelID string) {
	base := strings.TrimSuffix(baseURL, "/")
	headers := map[string]string{"Authorization": "Bearer " + apiKey}

	status, body, err := validateProbeDo(ctx, http.MethodGet, chat.CompatibleNodeModelsURL(base), headers, nil)
	if err != nil {
		writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeNetworkMessage(err)})
		return
	}
	// Auth errors — no point trying the chat fallback.
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "API key unauthorized"})
		return
	}

	// Verify via /chat/completions to avoid false-positive on public GET /models
	effectiveModel := modelID
	if effectiveModel == "" && len(body) > 0 {
		var modelsRes struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &modelsRes) == nil && len(modelsRes.Data) > 0 && modelsRes.Data[0].ID != "" {
			effectiveModel = modelsRes.Data[0].ID
		}
	}
	if effectiveModel != "" {
		payload, _ := json.Marshal(map[string]any{
			"model":      effectiveModel,
			"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
			"max_tokens": 1,
		})
		chatHeaders := map[string]string{
			"Authorization": "Bearer " + apiKey,
			"Content-Type":  "application/json",
		}
		chatStatus, _, cErr := validateProbeDo(ctx, http.MethodPost, chat.ChatCompletionsURL(base), chatHeaders, payload)
		if cErr == nil && (chatStatus == http.StatusUnauthorized || chatStatus == http.StatusForbidden) {
			writeNodeValidation(w, map[string]any{"valid": false, "error": "API key unauthorized"})
			return
		}
		if cErr != nil && status != http.StatusOK {
			writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeNetworkMessage(cErr)})
			return
		}
		if chatStatus == http.StatusOK {
			writeNodeValidation(w, map[string]any{"valid": true, "method": "chat"})
			return
		}
		if status != http.StatusOK {
			writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeChatStatusMessage(chatStatus), "method": "chat"})
			return
		}
	}

	if status == http.StatusOK {
		writeNodeValidation(w, map[string]any{"valid": true})
		return
	}

	writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeModelsStatusMessage(status)})
}

// validateAnthropicCompatibleNode probes GET {base}/models with x-api-key,
// falling back to a chat request when the model endpoint is absent.
func validateAnthropicCompatibleNode(w http.ResponseWriter, ctx context.Context, baseURL, apiKey, modelID string) {
	base := strings.TrimSuffix(strings.TrimSpace(baseURL), "/messages")
	headers := map[string]string{
		"x-api-key":         apiKey,
		"anthropic-version": "2023-06-01",
		"Authorization":     "Bearer " + apiKey,
	}

	status, _, err := validateProbeDo(ctx, http.MethodGet, base+"/models", headers, nil)
	if err != nil {
		writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeNetworkMessage(err)})
		return
	}
	if status == http.StatusOK {
		writeNodeValidation(w, map[string]any{"valid": true})
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "API key unauthorized"})
		return
	}

	if modelID != "" {
		payload, _ := json.Marshal(map[string]any{
			"model":      modelID,
			"messages":   []map[string]string{{"role": "user", "content": probeMessageContent}},
			"max_tokens": 1,
		})
		chatHeaders := map[string]string{
			"x-api-key":         apiKey,
			"anthropic-version": "2023-06-01",
			"Authorization":     "Bearer " + apiKey,
			"Content-Type":      "application/json",
		}
		chatStatus, _, err := validateProbeDo(ctx, http.MethodPost, base+"/chat/completions", chatHeaders, payload)
		if err != nil {
			writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeNetworkMessage(err)})
			return
		}
		if chatStatus == http.StatusOK {
			writeNodeValidation(w, map[string]any{"valid": true, "method": "chat"})
			return
		}
		writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeChatStatusMessage(chatStatus), "method": "chat"})
		return
	}

	writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeModelsStatusMessage(status)})
}

// validateCustomEmbeddingNode probes POST {base}/embeddings and reports the
// embedding dimension on success.
func validateCustomEmbeddingNode(w http.ResponseWriter, ctx context.Context, baseURL, apiKey, modelID string) {
	base := strings.TrimSuffix(strings.TrimSpace(baseURL), "/")
	if modelID == "" {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "Model ID required for embedding validation"})
		return
	}
	payload, _ := json.Marshal(map[string]any{"model": modelID, "input": "ping"})
	headers := map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}

	status, resBody, err := validateProbeDo(ctx, http.MethodPost, base+"/embeddings", headers, payload)
	if err != nil {
		writeNodeValidation(w, map[string]any{"valid": false, "error": validateNodeNetworkMessage(err)})
		return
	}
	if status == http.StatusOK {
		dims := embeddingDimension(resBody)
		payload := map[string]any{"valid": true, "method": "embeddings"}
		if dims > 0 {
			payload["dimensions"] = dims
		}
		writeNodeValidation(w, payload)
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		writeNodeValidation(w, map[string]any{"valid": false, "error": "API key unauthorized"})
		return
	}
	msg := fmt.Sprintf("Embeddings request failed (%d)", status)
	if errText := strings.TrimSpace(string(resBody)); errText != "" {
		msg += ": " + errText
	}
	writeNodeValidation(w, map[string]any{"valid": false, "error": msg, "method": "embeddings"})
}

// embeddingDimension extracts the vector length of the first embedding from a
// successful /embeddings response, or 0 when the shape is unexpected.
func embeddingDimension(body []byte) int {
	var res struct {
		Data []struct {
			Embedding []any `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil || len(res.Data) == 0 {
		return 0
	}
	return len(res.Data[0].Embedding)
}

// isValidHTTPURL reports whether v is an absolute http(s) URL with a host.
func isValidHTTPURL(v string) bool {
	parsed, err := url.Parse(v)
	if err != nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// loopbackRequestHosts are hosts considered local callers (upstream LOOPBACK_HOSTS).
//
// The set is only consulted when r.RemoteAddr did not parse as an IP: net/http
// always writes "host:port" there, so this is the malformed-address fallback.
// It is not a second, header-based locality test — the Host header is
// client-controlled and must never decide whether a caller is local.
var loopbackRequestHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}

// nodeRequestIsLocal reports whether the peer on the TCP connection is on a
// loopback address (127.0.0.1 or ::1). It inspects r.RemoteAddr only;
// client-supplied Host headers must never be trusted to determine locality,
// because "Host: localhost" from a remote socket is trivial to send and would
// otherwise disable every guard this function backs.
func nodeRequestIsLocal(r *http.Request) bool {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	remote = strings.Trim(strings.ToLower(remote), "[]")
	if ip := net.ParseIP(remote); ip != nil {
		return ip.IsLoopback()
	}
	return loopbackRequestHosts[remote]
}

// validateNodeNetworkMessage maps an outbound probe error to a user-friendly
// message, mirroring upstream route.js getErrorMessage.
func validateNodeNetworkMessage(err error) string {
	if err == nil {
		return ""
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "Request timeout - provider node not responding"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Request timeout - provider node not responding"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "DNS lookup failed - invalid domain or network issue"
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return "Connection refused - provider node offline or unreachable"
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return "SSL certificate verification failed"
	}
	return "Network connection failed - check URL and network connectivity"
}

// validateNodeModelsStatusMessage maps a /models probe status to a message.
func validateNodeModelsStatusMessage(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "API key unauthorized"
	case http.StatusNotFound:
		return "/models endpoint not found - try chat validation with model ID"
	default:
		if status >= 500 {
			return "Server error - try again later"
		}
		return fmt.Sprintf("Unexpected response (%d)", status)
	}
}

// validateNodeChatStatusMessage maps a /chat/completions probe status to a message.
func validateNodeChatStatusMessage(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "API key unauthorized"
	case http.StatusBadRequest:
		return "Invalid model or bad request"
	case http.StatusNotFound:
		return "Chat endpoint not found"
	default:
		if status >= 500 {
			return "Server error - try again later"
		}
		return fmt.Sprintf("Chat request failed (%d)", status)
	}
}
