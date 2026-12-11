package media

import (
	"io"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// The Fish Audio wire contract (upstream decolua/9router ca0a1345 +
// open-sse/handlers/ttsProviders/genericFormats.js fishAudio): the model id
// rides an HTTP `model` header rather than the JSON body, the voice is a
// reference_id (a cloned or preset voice model), and the synthesis endpoint is
// the configured base URL itself — appending a path double-slashes it.
//
// fish declares its models only in ttsConfig (registry_models + ProviderModelKinds
// here), so a caller that sends a bare model id must not have that id reused as
// the voice: only an explicit voice is sent as reference_id.

// fishTTSModel is the default model id the `model` header carries.
const fishTTSModel = "s2.1-pro-free"

// forwardFishTTS synthesizes speech through the Fish Audio endpoint, rotating
// accounts exactly like the other native TTS lanes.
func (h *MediaHandler) forwardFishTTS(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, input, voice, respFmt string) {
	var raw map[string]any
	_ = json.Unmarshal(body, &raw)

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
				return
			}
			handlerutil.WriteJSONError(w, http.StatusBadGateway, r.Context().Err().Error())
			return
		}
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "fish-audio", preferredConnID, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil || connData == nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: fish-audio")
			return
		}
		if _, seen := tried[conn.ID]; seen {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: fish-audio")
			return
		}
		tried[conn.ID] = struct{}{}

		status, msg, retryable, written := h.tryFishTTSConn(w, r, modelInfo, input, voice, respFmt, raw, conn, connData)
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

func (h *MediaHandler) tryFishTTSConn(w http.ResponseWriter, r *http.Request, modelInfo *chat.ModelInfo, input, voice, respFmt string, raw map[string]any, conn *models.ProviderConnection, connData *chat.ConnectionData) (int, string, bool, bool) {
	fishKey := chat.ExtractAPIKey(connData)
	if fishKey == "" {
		return http.StatusUnauthorized, "no API key found for fish-audio", true, false
	}

	// The model id travels the `model` header; a voice comes only from an
	// explicit source — the model's /voice segment first, then the body voice.
	// A bare model id is never reused as a voice.
	// A known model id is used as-is; anything else falls back to the default
	// (upstream parseModelVoice with the ttsConfig models). The /voice
	// segment always wins, then the body voice, and a bare model id is never
	// reused as a voice.
	modelID := fishTTSModel
	voiceID := ""
	model := strings.TrimSpace(modelInfo.Model)
	if idx := strings.Index(model, "/"); idx > 0 {
		if candidate := strings.TrimSpace(model[:idx]); providers.GetProviderModelKind("fish-audio", candidate) == "tts" {
			modelID = candidate
		}
		voiceID = strings.TrimSpace(model[idx+1:])
	} else if providers.GetProviderModelKind("fish-audio", model) == "tts" {
		modelID = model
	}
	if voiceID == "" && strings.TrimSpace(voice) != "" && voice != "alloy" && voice != "default" {
		voiceID = strings.TrimSpace(voice)
	}

	format := "mp3"
	if rf := strings.ToLower(strings.TrimSpace(respFmt)); rf != "" {
		format = rf
	}
	if format == "json" || format == "" {
		format = "mp3"
	}
	payload := map[string]any{
		"text":   input,
		"format": format,
	}
	if voiceID != "" {
		payload["reference_id"] = voiceID
	}
	payloadBytes, _ := json.Marshal(payload)

	providerCfg, _ := h.ChatH.GetProviderConfig("fish-audio", connData)
	targetURL := fishTTSURL(providerCfg, connData)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, strings.NewReader(string(payloadBytes)))
	if err != nil {
		return http.StatusInternalServerError, "failed to create fish-audio tts request", false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("model", modelID)
	authHeader := "Authorization"
	authScheme := "bearer"
	if providerCfg != nil {
		if providerCfg.AuthHeader != "" {
			authHeader = providerCfg.AuthHeader
		}
		if providerCfg.AuthScheme != "" {
			authScheme = providerCfg.AuthScheme
		}
	}
	handlerutil.SetAuthHeader(req, fishKey, authHeader, authScheme)
	if providerCfg != nil {
		for k, v := range providerCfg.StaticHeaders {
			req.Header.Set(k, v)
		}
	}

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return http.StatusBadGateway, clientErr.Error(), true, false
	}
	client = guardMediaRedirects(client)
	resp, err := client.Do(req)
	if err != nil {
		return http.StatusBadGateway, "fish-audio tts request failed: " + err.Error(), r.Context().Err() == nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody[:min(300, len(respBody))])
		msg := snippet
		var parsed map[string]any
		if err := json.Unmarshal(respBody, &parsed); err == nil {
			if m, ok := parsed["message"].(string); ok && m != "" {
				msg = m
			}
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
			return resp.StatusCode, msg, false, false
		}
		log.Warn("media", "fish-audio tts upstream error", "status", resp.StatusCode, "body", snippet)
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
		h.clearMediaAccountStateOnSuccess(r, conn.ID, modelInfo.Model)
	}
	h.trackTTSUsage("fish-audio", modelInfo.Model)
	h.writeTTSResponse(w, r, respFmt, respBody, fishMIMEType(format), format)
	return 0, "", false, true
}

// fishTTSURL is the configured base URL itself — the synthesis endpoint is the
// root, so no path is appended (the generic funnel's /v1/audio/speech is what
// produced the double path).
func fishTTSURL(cfg *providers.ProviderConfig, connData *chat.ConnectionData) string {
	if connData != nil && strings.TrimSpace(connData.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(connData.BaseURL), "/")
	}
	if cfg != nil && cfg.BaseURL != "" {
		return strings.TrimRight(cfg.BaseURL, "/")
	}
	return "https://api.fish.audio/v1/tts"
}

func fishMIMEType(format string) string {
	switch format {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}
