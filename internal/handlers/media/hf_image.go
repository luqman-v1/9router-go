package media

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"encoding/base64"
	json "encoding/json/v2"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// The HuggingFace Inference Providers router image lane (upstream
// decolua/9router#3155c4da, open-sse/handlers/ttsProviders-style
// imageProviders/huggingface.js).
//
// The router forwards the body to the provider untouched, and every mapped
// model is served by fal-ai: fal answers JSON ({ images: [{ url }] }) and
// wants its own payload (prompt, sync_mode, image_size, num_images, and the
// source image as image_url / image_urls). The generic funnel sent the OpenAI
// body verbatim to a URL with no model segment at all, and relayed the reply
// as raw bytes — so every mapped model failed with fal's 422
// "body.prompt: Field required".
//
// The legacy `{ inputs }` payload stays for a self-hosted endpoint (TGI): a
// connection whose base URL is its own already knows its model ids, and it
// answers raw image bytes.

// hfImageRouterBase is the default router host.
const hfImageRouterBase = "https://router.huggingface.co"

// isHFImageModel reports whether the request is a mapped HuggingFace image
// model, which is the only case this lane handles.
func isHFImageModel(modelInfo *chat.ModelInfo) bool {
	if modelInfo == nil {
		return false
	}
	switch modelInfo.Provider {
	case "huggingface", "hf":
	default:
		return false
	}
	_, ok := providers.HFImageMappingFor(modelInfo.Model)
	return ok
}

// hfImageRequestBody is the OpenAI-shaped image request.
type hfImageRequestBody struct {
	Prompt string `json:"prompt"`
	N      int    `json:"n"`
	Size   string `json:"size"`
	Image  string `json:"image"`
	Images []any  `json:"images"`
}

// hfSourceRefs collects the source-image references the caller sent, in the
// shapes the OpenAI wire uses (image, or an images array whose entries are
// strings or {url} objects).
func (req hfImageRequestBody) sourceRefs() []string {
	var refs []string
	refs = append(refs, req.Image)
	for _, raw := range req.Images {
		switch v := raw.(type) {
		case string:
			refs = append(refs, v)
		case map[string]any:
			if u, ok := v["url"].(string); ok {
				refs = append(refs, u)
			}
		}
	}
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			out = append(out, ref)
		}
	}
	return out
}

// handleHFImage serves a mapped HuggingFace image request: it builds the fal
// payload and the router URL, and answers in the OpenAI images shape.
func (h *MediaHandler) handleHFImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	entry, ok := providers.HFImageMappingFor(modelInfo.Model)
	if !ok {
		return fmt.Errorf("huggingface: %q is not a mapped router image model", modelInfo.Model)
	}
	var req hfImageRequestBody
	_ = json.Unmarshal(body, &req)

	preferredConnID := r.Header.Get("x-connection-id")
	if preferredConnID == "" {
		preferredConnID = r.Header.Get("x-provider-connection-id")
	}
	if preferredConnID == "" {
		preferredConnID = modelInfo.ConnectionID
	}
	usePinned := preferredConnID != ""
	excludeIDs := []string{}
	tried := make(map[string]struct{})
	var lastStatus int
	var lastMsg string
	for {
		if r.Context().Err() != nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return nil
			}
			handlerutil.WriteJSONError(w, http.StatusBadGateway, r.Context().Err().Error())
			return nil
		}
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "huggingface", preferredConnID, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil || connData == nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return nil
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: huggingface")
			return nil
		}
		if _, seen := tried[conn.ID]; seen {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return nil
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: huggingface")
			return nil
		}
		tried[conn.ID] = struct{}{}

		status, msg, retryable, written := h.tryHFImageConn(w, r, entry, req, conn, connData, modelInfo)
		if written {
			return nil
		}
		lastStatus, lastMsg = status, msg
		if usePinned || !retryable || r.Context().Err() != nil {
			handlerutil.WriteJSONError(w, lastStatus, lastMsg)
			return nil
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryHFImageConn(w http.ResponseWriter, r *http.Request, entry providers.HFImageMapping, req hfImageRequestBody, conn *models.ProviderConnection, connData *chat.ConnectionData, modelInfo *chat.ModelInfo) (int, string, bool, bool) {
	var apiKey string
	if connData != nil {
		apiKey = chat.ExtractAPIKey(connData)
	}
	if apiKey == "" {
		return http.StatusUnauthorized, "no API key found for huggingface", true, false
	}

	providerCfg, _ := h.ChatH.GetProviderConfig("huggingface", connData)
	base := hfImageRouterBase
	selfHosted := connData != nil && strings.TrimSpace(connData.BaseURL) != "" &&
		(providerCfg == nil || strings.TrimSpace(connData.BaseURL) != strings.TrimRight(providerCfg.ImageURL, "/"))
	if providerCfg != nil && providerCfg.ImageURL != "" && !selfHosted {
		base = strings.TrimRight(providerCfg.ImageURL, "/")
	}
	if selfHosted {
		base = strings.TrimRight(strings.TrimSpace(connData.BaseURL), "/")
	}

	// fal's own payload; the legacy Inference API payload for a self-hosted
	// endpoint, which already knows its own model ids and answers raw bytes.
	var payload map[string]any
	targetURL := base + "/" + entry.Path
	if selfHosted {
		targetURL = base + "/" + modelInfo.Model
		switch {
		case entry.IsImageToImage():
			refs := req.sourceRefs()
			if len(refs) == 0 {
				return http.StatusBadRequest, "HuggingFace: an image-to-image model requires a source image", false, false
			}
			payload = map[string]any{"inputs": h.hfRawBase64(r, refs[0]), "parameters": map[string]any{"prompt": req.Prompt}}
		default:
			payload = map[string]any{"inputs": req.Prompt}
		}
	} else {
		payload = map[string]any{"prompt": req.Prompt, "sync_mode": true}
		if req.N > 1 {
			payload["num_images"] = req.N
		}
		if size, ok := hfImageSize(req.Size); ok {
			payload["image_size"] = size
		}
		if entry.IsImageToImage() {
			refs := req.sourceRefs()
			if len(refs) == 0 {
				return http.StatusBadRequest, "HuggingFace: an image-to-image model requires a source image", false, false
			}
			if entry.EditField() == "image_url" {
				payload["image_url"] = hfFalImageRef(refs[0])
			} else {
				urls := make([]string, 0, len(refs))
				for _, ref := range refs {
					urls = append(urls, hfFalImageRef(ref))
				}
				payload[entry.EditField()] = urls
			}
		}
	}
	payloadBytes, _ := json.Marshal(payload)

	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return http.StatusInternalServerError, "failed to create huggingface image request", false, false
	}
	httpReq.Header.Set("Content-Type", "application/json")
	handlerutil.SetAuthHeader(httpReq, apiKey, "Authorization", "bearer")
	if providerCfg != nil {
		for k, v := range providerCfg.StaticHeaders {
			httpReq.Header.Set(k, v)
		}
	}

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return http.StatusBadGateway, clientErr.Error(), true, false
	}
	client = guardMediaRedirects(client)
	resp, err := client.Do(httpReq)
	if err != nil {
		return http.StatusBadGateway, "huggingface image request failed: " + err.Error(), r.Context().Err() == nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody[:min(300, len(respBody))])
		msg := snippet
		var parsed map[string]any
		if err := json.Unmarshal(respBody, &parsed); err == nil {
			if m, ok := parsed["error"].(string); ok && m != "" {
				msg = m
			}
		}
		log.Warn("media", "huggingface image upstream error", "status", resp.StatusCode, "body", snippet)
		backoff := 0
		if h.Repo != nil {
			backoff = h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
		}
		classification := providers.ClassifyError(resp.StatusCode, snippet, backoff, respBody)
		if classification.ShouldFallback && h.Repo != nil && !handlerutil.IsProbeContext(r.Context()) {
			cooldownSec := max(classification.CooldownMs/1000, 1)
			_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, modelInfo.Model, cooldownSec, classification.NewBackoffLevel)
		}
		return resp.StatusCode, msg, classification.ShouldFallback, false
	}

	images, perr := h.hfImageEntries(r, resp, respBody)
	if perr != nil {
		return http.StatusBadGateway, perr.Error(), false, false
	}
	if h.Repo != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
		h.clearMediaAccountStateOnSuccess(r, conn.ID, modelInfo.Model)
	}
	writeOpenAIImageJSON(w, images)
	return 0, "", false, true
}

// hfImageEntries reads the images out of a router reply: fal answers JSON
// ({ images: [{ url }] }, or a single image), while a self-hosted endpoint
// answers raw image bytes.
func (h *MediaHandler) hfImageEntries(r *http.Request, resp *http.Response, respBody []byte) ([]map[string]any, error) {
	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		var payload struct {
			Images []map[string]any `json:"images"`
			Image  map[string]any   `json:"image"`
		}
		if err := json.Unmarshal(respBody, &payload); err != nil {
			return nil, fmt.Errorf("huggingface: provider returned invalid JSON: %w", err)
		}
		entries := payload.Images
		if len(entries) == 0 && payload.Image != nil {
			entries = []map[string]any{payload.Image}
		}
		out := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			b64, err := h.hfImageToBase64(r, entry)
			if err != nil {
				return nil, err
			}
			if b64 != "" {
				out = append(out, map[string]any{"b64_json": b64})
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("huggingface: provider returned no image")
		}
		return out, nil
	}
	return []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(respBody)}}, nil
}

// hfImageToBase64 accepts fal's answer shapes: a data URI, or a URL the
// gateway fetches itself (the URL is fal's own signed CDN link, and the client
// cannot read it — the gateway is the one talking to the router).
func (h *MediaHandler) hfImageToBase64(r *http.Request, entry map[string]any) (string, error) {
	value, _ := entry["url"].(string)
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if !strings.HasPrefix(strings.ToLower(value), "data:") {
		fetched, err := h.fetchHFImageURL(r, value)
		if err != nil {
			return "", fmt.Errorf("huggingface: fetch provider image: %w", err)
		}
		return base64.StdEncoding.EncodeToString(fetched), nil
	}
	if idx := strings.Index(value, ","); idx >= 0 {
		return value[idx+1:], nil
	}
	return "", fmt.Errorf("huggingface: malformed data URI in provider image")
}

// fetchHFImageURL downloads a provider image URL with the gateway's own client,
// bounded in size and redirect-aware.
func (h *MediaHandler) fetchHFImageURL(r *http.Request, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	client = guardMediaRedirects(client)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

// writeOpenAIImageJSON answers in the OpenAI images shape.
func writeOpenAIImageJSON(w http.ResponseWriter, images []map[string]any) {
	payload := map[string]any{
		"created": time.Now().Unix(),
		"data":    images,
	}
	out, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// hfImageSize maps an OpenAI-style "WxH" to fal's {width,height}; anything
// else is left to the provider default.
func hfImageSize(size string) (map[string]any, bool) {
	parts := strings.Split(strings.TrimSpace(size), "x")
	if len(parts) != 2 {
		return nil, false
	}
	width, errW := parsePositiveInt(parts[0])
	height, errH := parsePositiveInt(parts[1])
	if errW != nil || errH != nil {
		return nil, false
	}
	return map[string]any{"width": width, "height": height}, true
}

// hfFalImageRef accepts a URL or a data URI as-is; a bare base64 string becomes
// a data URI (fal does not take raw base64).
func hfFalImageRef(value string) string {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "data:") {
		return value
	}
	return "data:image/png;base64," + value
}

// hfRawBase64 is the legacy payload's raw base64: a data URI is stripped, a
// remote URL is downloaded, and a bare base64 string rides as-is. The legacy
// Inference API payload takes raw base64, not a URL or a data URI.
func (h *MediaHandler) hfRawBase64(r *http.Request, value string) string {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "data:"):
		if idx := strings.Index(value, ","); idx >= 0 {
			return value[idx+1:]
		}
		return value
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		fetched, err := h.fetchHFImageURL(r, value)
		if err != nil {
			return value
		}
		return base64.StdEncoding.EncodeToString(fetched)
	default:
		return value
	}
}

func parsePositiveInt(s string) (int, error) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || len(s) > 5 {
		return 0, fmt.Errorf("not a size")
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a size")
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}
