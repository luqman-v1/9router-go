package media

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Grok native TTS wire, ported from open-sse/handlers/ttsProviders/xai.js
// (upstream daba1e00). The request shape - voice_id plus output_format.codec -
// is the native one, so the OpenAI-compatible funnel cannot serve it.

const (
	grokTTSDefaultModel = "grok-tts"
	grokTTSDefaultVoice = "eve"
	grokTTSDefaultURL   = "https://api.x.ai/v1/tts"
)

var grokTTSAudioTypes = map[string]string{
	"mp3":   "audio/mpeg",
	"wav":   "audio/wav",
	"pcm":   "audio/pcm",
	"mulaw": "audio/basic",
	"ulaw":  "audio/basic",
	"alaw":  "audio/alaw",
}

// parseGrokTTSVoice reads "grok-tts/<voice>" against the single known model
// (port of _base.js parseModelVoice for this adapter).
func parseGrokTTSVoice(model string) string {
	if voice, ok := strings.CutPrefix(model, grokTTSDefaultModel+"/"); ok && voice != "" {
		return voice
	}
	return grokTTSDefaultVoice
}

// grokTTSVoiceID prefers the explicit voice_id / voice field, then the voice
// spelled inside the model id (upstream xai.js synthesize).
func grokTTSVoiceID(raw map[string]any, voice, model string) string {
	for _, key := range []string{"voice_id", "voice"} {
		if v, ok := raw[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if strings.TrimSpace(voice) != "" {
		return strings.TrimSpace(voice)
	}
	return parseGrokTTSVoice(model)
}

// forwardXAITTS rotates xAI accounts exactly like the ElevenLabs lane.
func (h *MediaHandler) forwardXAITTS(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, input, voice, respFmt string) {
	if modelInfo.Model != grokTTSDefaultModel && !strings.HasPrefix(modelInfo.Model, grokTTSDefaultModel+"/") {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Unsupported Grok speech model")
		return
	}
	var raw map[string]any
	_ = json.Unmarshal(body, &raw)

	preferred := preferredMediaConnID(r, modelInfo)
	usePinned := preferred != ""
	excludeIDs := []string{}
	tried := make(map[string]struct{})
	var lastStatus int
	var lastMsg string
	for {
		if r.Context().Err() != nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusBadGateway, r.Context().Err().Error())
			return
		}
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "xai", preferred, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil || connData == nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: xai")
			return
		}
		if _, seen := tried[conn.ID]; seen {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: xai")
			return
		}
		tried[conn.ID] = struct{}{}
		status, msg, retryable, written := h.tryXAITTSConn(w, r, modelInfo, input, voice, respFmt, raw, conn, connData)
		if written {
			return
		}
		lastStatus, lastMsg = status, msg
		if usePinned || !retryable || r.Context().Err() != nil {
			handlerutil.WriteJSONError(w, lastStatus, lastMsg)
			return
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryXAITTSConn(w http.ResponseWriter, r *http.Request, modelInfo *chat.ModelInfo, input, voice, respFmt string, raw map[string]any, conn *models.ProviderConnection, connData *chat.ConnectionData) (int, string, bool, bool) {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return http.StatusUnauthorized, "no API key found for xai", true, false
	}

	codec := ""
	if of, ok := raw["output_format"].(map[string]any); ok {
		if c, ok := of["codec"].(string); ok && strings.TrimSpace(c) != "" {
			codec = strings.TrimSpace(c)
		}
	}
	if codec == "" {
		if respFmt == "" || respFmt == "json" {
			codec = "mp3"
		} else {
			codec = respFmt
		}
	}
	audioType, ok := grokTTSAudioTypes[codec]
	if !ok {
		return http.StatusBadRequest, "Unsupported Grok speech output format", false, false
	}
	withTimestamps, _ := raw["with_timestamps"].(bool)

	payload := map[string]any{
		"text":     input,
		"voice_id": grokTTSVoiceID(raw, voice, modelInfo.Model),
		"language": "auto",
	}
	if lang, ok := raw["language"].(string); ok && strings.TrimSpace(lang) != "" {
		payload["language"] = strings.TrimSpace(lang)
	}
	if of, ok := raw["output_format"].(map[string]any); ok {
		out := make(map[string]any, len(of)+1)
		for k, v := range of {
			out[k] = v
		}
		out["codec"] = codec
		payload["output_format"] = out
	} else {
		payload["output_format"] = map[string]any{"codec": codec}
	}
	for _, key := range []string{"speed", "optimize_streaming_latency", "text_normalization", "with_timestamps", "replace"} {
		if v, ok := raw[key]; ok && v != nil {
			payload[key] = v
		}
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return http.StatusInternalServerError, "failed to build grok tts payload", false, false
	}

	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, grokTTSURL(h.ChatH, connData), bytes.NewReader(payloadBytes))
	if err != nil {
		return http.StatusInternalServerError, "failed to create grok tts request", false, false
	}
	httpReq.Header.Set("Content-Type", "application/json")
	providerCfg, _ := h.ChatH.GetProviderConfig("xai", connData)
	authHeader, authScheme := "Authorization", "bearer"
	if providerCfg != nil {
		if providerCfg.AuthHeader != "" {
			authHeader = providerCfg.AuthHeader
		}
		if providerCfg.AuthScheme != "" {
			authScheme = providerCfg.AuthScheme
		}
		for k, v := range providerCfg.StaticHeaders {
			httpReq.Header.Set(k, v)
		}
	}
	handlerutil.SetAuthHeader(httpReq, apiKey, authHeader, authScheme)

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return http.StatusBadGateway, clientErr.Error(), true, false
	}
	client = guardMediaRedirects(client)
	resp, err := client.Do(httpReq)
	if err != nil {
		return http.StatusBadGateway, "grok tts request failed: " + err.Error(), r.Context().Err() == nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return http.StatusBadGateway, "failed to read grok tts response", true, false
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody[:min(300, len(respBody))])
		msg := "Grok speech synthesis failed"
		var parsed map[string]any
		if json.Unmarshal(respBody, &parsed) == nil {
			if e, ok := parsed["error"].(map[string]any); ok {
				if m, ok := e["message"].(string); ok && m != "" {
					msg = m
				}
			} else if m, ok := parsed["message"].(string); ok && m != "" {
				msg = m
			}
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
			return resp.StatusCode, msg, false, false
		}
		log.Warn("media", "grok tts upstream error", "status", resp.StatusCode, "body", snippet)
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

	if h.Repo != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
		if !handlerutil.IsProbeContext(r.Context()) {
			_ = h.Repo.UnlockConnectionModel(r.Context(), conn.ID, modelInfo.Model)
		}
	}
	h.trackTTSUsage("xai", modelInfo.Model)

	if respFmt == "json" && !withTimestamps {
		// Base64 envelope, the shape writeTTSResponse already serves the
		// other lanes with.
		h.writeTTSResponse(w, r, respFmt, respBody, audioType, codec)
		return 0, "", false, true
	}
	contentType := audioType
	if withTimestamps {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(respBody)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBody)
	return 0, "", false, true
}

func grokTTSURL(chatH *chat.ChatHandler, connData *chat.ConnectionData) string {
	if connData != nil && strings.TrimSpace(connData.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(connData.BaseURL), "/")
	}
	if cfg, err := chatH.GetProviderConfig("xai", connData); err == nil && cfg != nil && cfg.TTSURL != "" {
		return strings.TrimRight(cfg.TTSURL, "/")
	}
	return grokTTSDefaultURL
}
