package media

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/codexplan"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/usagetracker"
)

// Codex has no image endpoint of its own: its image models are Responses-API
// models that emit an image_generation_call item. Before this lane existed a
// /v1/images/generations request for one of them fell through the generic
// forwarder and was POSTed to <base>/v1/images/generations, which the ChatGPT
// backend does not serve — and, because nothing parsed the upstream frames,
// every Codex image turn was recorded with zero tokens. Upstream parity:
// open-sse/handlers/imageProviders/codex.js, and commit e10da160 for the usage
// accounting this lane threads through the response path.

const (
	codexImageModelSuffix = "-image"
	codexImageRefDetail   = "high"
	// The gpt-image-* ids name the tool's own model, so the Responses call is
	// answered by the main model and the id travels in the tool definition.
	codexImagesMainModel     = providers.CodexImagesMainModel
	codexImagesFallbackModel = providers.CodexImagesFallbackModel
)

var codexToolImageModels = map[string]bool{
	"gpt-image-1.5":          true,
	"gpt-image-2":            true,
	"gpt-image-2.5":          true,
	"gpt-image-2.5-flare":    true,
	"gpt-image-2.5-sunburst": true,
	"gpt-image-2.6-flare":    true,
	"gpt-image-2.6-sunburst": true,
}

// codexImageRequest is the OpenAI image shape a caller posts, plus the
// reference images the Responses content array carries.
type codexImageRequest struct {
	Prompt       string   `json:"prompt"`
	Model        string   `json:"model"`
	Image        string   `json:"image"`
	Images       []string `json:"images"`
	ImageDetail  string   `json:"image_detail"`
	Size         string   `json:"size"`
	Quality      string   `json:"quality"`
	Background   string   `json:"background"`
	OutputFormat string   `json:"output_format"`
	// N is parsed only so the caller's copy of the field is not silently
	// dropped: upstream answers with exactly one image regardless, and
	// returning two would mean a second Responses round trip.
	N int `json:"n"`
	// OutputCompression is the native PNG/WebP compression level the caller
	// asked for. Any explicit value is outside the native edit scope, which
	// only accepts the upstream default, so such a request keeps the
	// Responses path where its output controls are honoured.
	OutputCompression int `json:"output_compression"`
}

// codexImageUsage is the recorded shape. Cached and reasoning tokens are
// carried only when the upstream sent usable integers, mirroring
// normalizeResponsesUsage.
type codexImageUsage struct {
	PromptTokens     int  `json:"prompt_tokens"`
	CompletionTokens int  `json:"completion_tokens"`
	TotalTokens      int  `json:"total_tokens"`
	CachedTokens     *int `json:"cached_tokens,omitempty"`
	ReasoningTokens  *int `json:"reasoning_tokens,omitempty"`
	// Reported is the upstream usage object exactly as it arrived. Clients get
	// it back in the image response, so a member upstream added that this
	// struct does not model still reaches them (upstream readImageUsage keeps
	// `reported` for exactly this).
	Reported map[string]any `json:"-"`
}

// handleCodexImage serves a Codex image generation request through the
// Responses API, rotating accounts in the same shape as the Antigravity image
// lane.
func (h *MediaHandler) handleCodexImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	if handlerutil.GetServiceKind(r.Context()) == "" {
		r = r.WithContext(handlerutil.WithServiceKind(r.Context(), "image"))
	}
	var req codexImageRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("parse codex image request: %w", err)
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return fmt.Errorf("missing required field: prompt")
	}

	// The router already resolved the model id for this request, so that is the
	// authoritative spelling; the raw body field only fills in for a direct
	// call, where it may still carry the provider prefix a client typed.
	model := modelInfo.Model
	if model == "" {
		model = strings.TrimSpace(req.Model)
		model = strings.TrimPrefix(model, modelInfo.Provider+"/")
		model = strings.TrimPrefix(model, "cx/")
	}
	cleanModel, _, _ := codexImageModels(model)
	scope := codexEditScopeFor(model, &req)

	pinned := modelInfo.ConnectionID
	if pinned == "" {
		pinned = imagePinnedConnectionID(r)
	}
	usePinned := pinned != ""
	var excludeIDs []string
	var lastErr error
	planSkipped := false
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "codex", pinned, excludeIDs, cleanModel)
		if err != nil || conn == nil {
			if lastErr != nil {
				return lastErr
			}
			if planSkipped {
				return fmt.Errorf("no ChatGPT account entitled to image generation (paid ChatGPT plan required)")
			}
			return fmt.Errorf("no active connection for codex: %w", err)
		}
		// ChatGPT Free accounts have the image_generation tool stripped
		// server-side (upstream answers 400 "Tool choice 'image_generation'
		// must be specified with 'tools' parameter"), and a 400 is not
		// fallback-eligible, so the request would die on the first Free
		// account even with a paid one available. Skip them without locking:
		// they stay usable for chat. Unknown plan is allowed so accounts
		// without plan claims keep working (upstream b08f12d5).
		if !usePinned && codexplan.Type(chat.ExtractAPIKey(connData), connData.ProviderSpecificData) == "free" {
			planSkipped = true
			excludeIDs = append(excludeIDs, conn.ID)
			continue
		}
		attemptErr := h.tryCodexImageConn(w, r, &req, scope, cleanModel, conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		if usePinned {
			return lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

// codexImageModels splits the catalog id into the model that answers the
// Responses call and the image-generation tool model it carries, mirroring
// resolveCodexImageModels upstream.
func (h *MediaHandler) tryCodexImageConn(w http.ResponseWriter, r *http.Request, req *codexImageRequest, scope codexEditScope, cleanModel string, conn *models.ProviderConnection, connData *chat.ConnectionData) error {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return fmt.Errorf("no API key found for codex connection %s", conn.ID)
	}
	refreshed, _, err := h.ChatH.RefreshOAuthTokenIfExpired(conn.ID, apiKey)
	if err == nil && refreshed != "" {
		apiKey = refreshed
	}

	providerCfg, err := h.ChatH.GetProviderConfig("codex", connData)
	if err != nil {
		return fmt.Errorf("get codex config: %w", err)
	}
	targetURL := strings.TrimRight(providerCfg.BaseURL, "/")
	if connData != nil && strings.TrimSpace(connData.BaseURL) != "" {
		targetURL = strings.TrimRight(strings.TrimSpace(connData.BaseURL), "/")
	}
	if targetURL == "" {
		return fmt.Errorf("no Codex responses endpoint configured")
	}
	if scope.native {
		// The native edit endpoint is the base's images/edits sibling, whether
		// that base is a Responses endpoint, a bare host, or a gateway path.
		targetURL = codexNativeEditURL(targetURL)
	}

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return clientErr
	}
	// The client is the chat handler's shared one; guard its redirects so a
	// 302 on this image call cannot walk into a private address.
	client = guardMediaRedirects(client)

	if scope.native {
		return h.tryCodexNativeEditConn(w, r, req, scope.model, targetURL, providerCfg, apiKey, client, cleanModel, conn, connData)
	}

	currentResponsesModel := scope.model
	for {
		payload, err := codexImageBody(req, currentResponsesModel, codexImageToolModel(scope.model))
		if err != nil {
			return err
		}

		httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("create codex image request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream, application/json")
		for k, v := range providerCfg.StaticHeaders {
			httpReq.Header.Set(k, v)
		}
		handlerutil.SetAuthHeader(httpReq, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)

		resp, err := client.Do(httpReq)
		if err != nil {
			return fmt.Errorf("codex image request failed: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusBadRequest && strings.HasPrefix(currentResponsesModel, "gpt-6-sol") && isCodexGpt6SolUnsupported(respBody) {
				log.Warn("media", "codex image gpt-6-sol unsupported, falling back to gpt-5.6-terra", "conn", conn.ID)
				currentResponsesModel = codexImagesFallbackModel
				continue
			}
			return h.codexImageUpstreamError(r, resp.StatusCode, respBody, conn, cleanModel)
		}

		image, usage, streamErr := parseCodexImageStream(resp.Body)
		_ = resp.Body.Close()
		if image == "" {
			if streamErr != "" {
				return fmt.Errorf("codex image generation failed: %s", streamErr)
			}
			return fmt.Errorf("codex did not return an image: the account may not be entitled (paid ChatGPT plan required)")
		}

		h.recordCodexImageUsage(usage, cleanModel, conn, connData)
		h.finishCodexImageConn(conn, cleanModel)
		return writeCodexImageJSON(w, image, usage)
	}
}

// codexImageToolModel returns the image-generation tool id a Responses call
// carries for the given request model, or "" when the model answers the
// Responses call directly (a *-image virtual model).
func codexImageToolModel(model string) string {
	_, _, toolModel := codexImageModels(model)
	return toolModel
}

// tryCodexNativeEditConn performs one native Images edits attempt. The native
// endpoint answers a plain JSON body, so there is no stream to parse and no
// gpt-6-sol fallback: the request carries the image-model id the endpoint
// expects and the model is fixed for the turn.
func (h *MediaHandler) tryCodexNativeEditConn(w http.ResponseWriter, r *http.Request, req *codexImageRequest, model, targetURL string, providerCfg *providers.ProviderConfig, apiKey string, client *http.Client, cleanModel string, conn *models.ProviderConnection, connData *chat.ConnectionData) error {
	payload, err := codexNativeEditBody(model, req)
	if err != nil {
		return err
	}

	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create codex image request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	for k, v := range providerCfg.StaticHeaders {
		httpReq.Header.Set(k, v)
	}
	handlerutil.SetAuthHeader(httpReq, apiKey, providerCfg.AuthHeader, providerCfg.AuthScheme)

	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("codex image request failed: %w", err)
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return h.codexImageUpstreamError(r, resp.StatusCode, respBody, conn, cleanModel)
	}

	image, err := codexNativeEditJSON(respBody)
	if err != nil {
		return err
	}
	nativeUsage := codexNativeUsage(respBody)
	h.recordCodexImageUsage(nativeUsage, cleanModel, conn, connData)
	h.finishCodexImageConn(conn, cleanModel)
	return writeCodexImageJSON(w, image, nativeUsage)
}

// codexImageUpstreamError classifies a failed upstream response and locks the
// account so the rotation moves on instead of hammering it. A probe reads
// production state to decide what to display and must never clear or extend it.
func (h *MediaHandler) codexImageUpstreamError(r *http.Request, status int, body []byte, conn *models.ProviderConnection, cleanModel string) error {
	text := string(body)
	if len(text) > 300 {
		text = text[:300]
	}
	log.Warn("media", "codex image error", "status", status, "body", text)
	if h.Repo != nil && conn != nil && !handlerutil.IsProbeContext(r.Context()) {
		if classification := providers.ClassifyError(status, text, 0, body); classification.ShouldFallback {
			cooldownSec := max(classification.CooldownMs/1000, 1)
			_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, cleanModel, cooldownSec, classification.NewBackoffLevel)
		}
	}
	return fmt.Errorf("codex image failed with status %d: %s", status, text)
}

// finishCodexImageConn marks the account used and records the recent request
// the dashboard shows.
func (h *MediaHandler) finishCodexImageConn(conn *models.ProviderConnection, cleanModel string) {
	if h.Repo != nil && conn != nil {
		h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Model:     cleanModel,
		Provider:  "codex",
		Status:    "ok",
	}, h.Repo)
}

// recordCodexImageUsage writes the token row the upstream reported. An image
// turn with no usage is recorded as nothing at all rather than as zeros: a zero
// row is indistinguishable from a turn that was never billed.
func (h *MediaHandler) recordCodexImageUsage(usage *codexImageUsage, cleanModel string, conn *models.ProviderConnection, connData *chat.ConnectionData) {
	if usage == nil || h.Repo == nil {
		return
	}
	connID := ""
	if conn != nil {
		connID = conn.ID
	}
	connKey := ""
	if connData != nil {
		connKey = chat.ExtractAPIKey(connData)
	}
	cached := 0
	if usage.CachedTokens != nil {
		cached = *usage.CachedTokens
	}
	reasoning := 0
	if usage.ReasoningTokens != nil {
		reasoning = *usage.ReasoningTokens
	}
	meta := fmt.Sprintf(`{"provider":"codex","model":"%s","connectionId":"%s"}`, cleanModel, connID)
	tokens := fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"cached_tokens":%d,"reasoning_tokens":%d}`,
		usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, cached, reasoning)
	if err := h.Repo.InsertUsageHistory("codex", cleanModel, connID, maskMediaAPIKey(connKey), "/v1/images/generations",
		usage.PromptTokens, usage.CompletionTokens, 0, "success", usage.TotalTokens, meta, tokens); err != nil {
		log.Error("media", "codex image usage insert failed", "error", err)
	}
}

// maskMediaAPIKey hides everything but the tail of a key before it reaches the
// usage table.
func maskMediaAPIKey(key string) string {
	if len(key) <= 8 {
		return key
	}
	return strings.Repeat("*", len(key)-4) + key[len(key)-4:]
}

// writeCodexImageJSON answers a collecting caller in the OpenAI image shape,
// carrying the usage the upstream reported: an `usage` member mirroring the
// upstream object, and the X-Usage-* headers plus Access-Control-Expose-Headers
// so a browser client can read them (upstream decolua/9router#c430752d). No
// usage means neither appears, so the response stays byte-identical to the old
// shape for a turn the upstream never billed.
func writeCodexImageJSON(w http.ResponseWriter, imageB64 string, usage *codexImageUsage) error {
	payload := map[string]any{
		"created": time.Now().Unix(),
		"data":    []any{map[string]any{"b64_json": imageB64}},
	}
	if usage != nil {
		if len(usage.Reported) > 0 {
			payload["usage"] = usage.Reported
		} else {
			payload["usage"] = usage
		}
		headers := map[string]string{
			"X-Usage-Prompt-Tokens":     strconv.Itoa(usage.PromptTokens),
			"X-Usage-Completion-Tokens": strconv.Itoa(usage.CompletionTokens),
			"X-Usage-Total-Tokens":      strconv.Itoa(usage.TotalTokens),
		}
		exposed := make([]string, 0, len(headers))
		for _, name := range []string{"X-Usage-Prompt-Tokens", "X-Usage-Completion-Tokens", "X-Usage-Total-Tokens"} {
			w.Header().Set(name, headers[name])
			exposed = append(exposed, name)
		}
		w.Header().Set("Access-Control-Expose-Headers", strings.Join(exposed, ", "))
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal codex image response: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
	return nil
}
