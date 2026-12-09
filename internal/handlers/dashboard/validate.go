package dashboard

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/tls"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"9router/proxy/internal/customjson"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

const probeMessageContent = "Hi there, how are you?"

// ClassifyUpstreamNetworkError classifies network errors during probe/models fetch.
// Parity with decolua/9router#4843.
func ClassifyUpstreamNetworkError(err error) (int, string, string) {
	if err == nil {
		return http.StatusOK, "", ""
	}
	var netErr net.Error
	if (errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", "Request timeout - provider node not responding"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "DNS lookup failed - invalid domain or network issue"
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "Connection refused - provider node offline or unreachable"
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "SSL certificate verification failed"
	}
	// Fallback for general network or system error
	return http.StatusBadGateway, "UPSTREAM_UNREACHABLE", err.Error()
}

// validateProbeTimeout mirrors upstream's AbortSignal.timeout(8000) on probes.
const validateProbeTimeout = 8 * time.Second

// probeClientKey carries the *http.Client a probe should use (e.g. the
// connection's proxy-bound client during a dashboard connection test).
type probeClientKey struct{}

// withProbeClient makes validateProbeDo dial through client instead of
// http.DefaultClient. A nil client keeps the default.
func withProbeClient(ctx context.Context, client *http.Client) context.Context {
	if client == nil {
		return ctx
	}
	return context.WithValue(ctx, probeClientKey{}, client)
}

var directProbeClient = &http.Client{
	Transport: &http.Transport{
		Proxy: nil, // direct connection to bypass proxy allowlist
	},
}

func isProxyFailure(err error, resp *http.Response) bool {
	if resp != nil && resp.StatusCode == http.StatusForbidden {
		if resp.Header.Get("X-Proxy-Error") != "" || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/plain") {
			return true
		}
	}
	if err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "proxy") || strings.Contains(errStr, "connect tunnel failed") || strings.Contains(errStr, "blocked-by-allowlist") || strings.Contains(errStr, "forbidden") {
			return true
		}
	}
	return false
}

// validateProbeDo performs an outbound probe request and returns the status code
// plus the (truncated) response body. Package-level so tests can stub the
// upstream call instead of hitting the network.
var validateProbeDo = func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, validateProbeTimeout)
	defer cancel()
	// A caller-supplied identity always wins; an unset one would go out as the
	// Go default, which Cloudflare-fronted catalogues (Nous Research) answer
	// with HTTP 403 "Attention Required!".
	headers = handlerutil.WithDefaultUserAgent(headers)
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := http.DefaultClient
	if c, ok := ctx.Value(probeClientKey{}).(*http.Client); ok && c != nil {
		client = c
	}
	resp, err := client.Do(req)
	if isProxyFailure(err, resp) {
		if resp != nil {
			resp.Body.Close()
		}
		var directReader io.Reader
		if len(body) > 0 {
			directReader = bytes.NewReader(body)
		}
		if directReq, dErr := http.NewRequestWithContext(ctx, method, rawURL, directReader); dErr == nil {
			for k, v := range headers {
				directReq.Header.Set(k, v)
			}
			if directResp, dErr2 := directProbeClient.Do(directReq); dErr2 == nil {
				resp = directResp
				err = nil
			}
		}
	}
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

// validateOutcome is the result of a key probe. supported=false means this
// backend cannot probe the provider at all.
type validateOutcome struct {
	valid     bool
	message   string
	supported bool
}

// HandleValidateProvider handles POST /api/providers/validate.
// Mirrors upstream src/app/api/providers/validate/route.js: it answers
// {valid, supported, error} instead of upstream's {valid, error}.
func (h *DashboardHandler) HandleValidateProvider(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req struct {
		Provider             string         `json:"provider"`
		APIKey               string         `json:"apiKey"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
		// ValidateOnly and ModelID only apply to custom JSON nodes: saving a
		// connection checks configuration, a test request names its model.
		ValidateOnly bool   `json:"validateOnly"`
		ModelID      string `json:"modelId"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	provider := providers.ResolveAlias(strings.TrimSpace(req.Provider))
	if provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider and API key required")
		return
	}

	// Custom provider nodes (OpenAI-compatible, Anthropic-compatible, Custom Embedding)
	if h.Repo != nil {
		if node, nodeData, err := h.Repo.GetProviderNodeByID(provider); err == nil && node != nil {
			if nodeData != nil && nodeData.APIType == customjson.APIType {
				handlerutil.WriteJSON(w, http.StatusOK, validateCustomJSONConnection(r.Context(), nodeData, req.APIKey, strings.TrimSpace(req.ModelID), req.ValidateOnly))
				return
			}
			h.validateProviderNodeConnection(w, r, node, nodeData, req.APIKey, req.ProviderSpecificData)
			return
		}
	}

	cfg, known := providers.KnownProviders[provider]
	// ollama-local needs no key; noAuth providers are valid without one.
	if req.APIKey == "" && provider != "ollama-local" && !(known && cfg.NoAuth) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider and API key required")
		return
	}
	if !known {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider validation not supported")
		return
	}

	out := validateProviderKey(r.Context(), provider, cfg, req.APIKey, req.ProviderSpecificData)
	if !out.supported {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider validation not supported")
		return
	}

	payload := map[string]any{"valid": out.valid, "supported": true, "error": nil}
	if !out.valid {
		message := out.message
		if message == "" {
			message = "Invalid API key"
		}
		payload["error"] = message
	}
	handlerutil.WriteJSON(w, http.StatusOK, payload)
}

func validateRandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := crand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}

func validateTruncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func validateAuthHeaders(cfg providers.ProviderConfig, apiKey string) map[string]string {
	headers := map[string]string{}
	for k, v := range cfg.StaticHeaders {
		headers[k] = v
	}
	header := cfg.AuthHeader
	if header == "" {
		header = "Authorization"
	}
	switch cfg.AuthScheme {
	case "raw":
		headers[header] = apiKey
	default:
		headers[header] = "Bearer " + apiKey
	}
	return headers
}

// validateModelsURL derives the listing endpoint from a chat completions URL,
// mirroring upstream's replace(/\/chat\/completions$/, "/models").
func validateModelsURL(baseURL string) string {
	url := strings.TrimSuffix(strings.TrimSpace(baseURL), "/")
	switch {
	case strings.HasSuffix(url, "/chat/completions"):
		return strings.TrimSuffix(url, "/chat/completions") + "/models"
	case strings.HasSuffix(url, "/chatbot"):
		return strings.TrimSuffix(url, "/chatbot") + "/models"
	}
	return url
}

// validateDefaultModel is upstream's getDefaultModel: the provider's first
// registry model, used as the probe payload model.
func validateDefaultModel(provider string) string {
	if models := providers.GetProviderModels(provider); len(models) > 0 {
		return models[0]
	}
	return "test"
}
