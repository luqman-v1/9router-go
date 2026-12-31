package media

import (
	"bytes"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/usagetracker"
)

func (h *MediaHandler) forwardTTSRequest(w http.ResponseWriter, r *http.Request, body []byte) {
	if handlerutil.GetServiceKind(r.Context()) == "" {
		r = r.WithContext(handlerutil.WithServiceKind(r.Context(), "tts"))
	}
	var req struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		Voice          string `json:"voice"`
		ResponseFormat string `json:"response_format"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Missing required field: input")
		return
	}

	// Gate here, not in forwardMediaRequest: the edge-tts and google-tts
	// branches below resolve the model and synthesise locally, never reaching
	// the shared funnel. Gating only the funnel would leave those two paths
	// serving a restricted key.
	if !h.ChatH.EnforceModelAccess(w, r, req.Model) {
		return
	}
	modelInfo, err := h.ChatH.ResolveModel(r.Context(), req.Model)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// 1. edge-tts
	if modelInfo.Provider == "edge-tts" {
		voice := req.Voice
		if voice == "" || voice == "alloy" || voice == "default" {
			voice = strings.Split(modelInfo.Model, "/")[0]
		}
		if voice == "" || voice == "edge-tts" {
			voice = "en-US-AriaNeural"
		}
		audio, err := SynthesizeEdgeTTS(r.Context(), h.Client, req.Input, voice)
		if err != nil {
			log.Error("media", "edge-tts synthesis failed", "error", err)
			handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		h.writeTTSResponse(w, r, req.ResponseFormat, audio, "audio/mpeg", "mp3")
		h.trackTTSUsage(modelInfo.Provider, modelInfo.Model)
		return
	}

	// 2. google-tts
	if modelInfo.Provider == "google-tts" {
		lang := req.Voice
		if lang == "" || lang == "alloy" || lang == "default" {
			lang = strings.Split(modelInfo.Model, "/")[0]
		}
		if lang == "" || lang == "google-tts" {
			lang = "en"
		}
		audio, err := SynthesizeGoogleTTS(r.Context(), h.Client, req.Input, lang)
		if err != nil {
			log.Error("media", "google-tts synthesis failed", "error", err)
			handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		h.writeTTSResponse(w, r, req.ResponseFormat, audio, "audio/mpeg", "mp3")
		h.trackTTSUsage(modelInfo.Provider, modelInfo.Model)
		return
	}

	// 3. nvidia
	if modelInfo.Provider == "nvidia" {
		h.forwardNvidiaTTS(w, r, body, modelInfo, req.Input, req.Voice, req.ResponseFormat)
		return
	}
	// 4. ollama-local (phonon): OpenAI-compatible /v1/audio/speech on the
	// local daemon. The body is forwarded verbatim to the configured Ollama
	// host; the registry kind (ProviderModelKinds) keeps the phonon ids out of
	// the LLM list and publishes AudioOutput (upstream ollama-local.js
	// ttsConfig, commit 31a9d262).
	if modelInfo.Provider == "ollama-local" {
		h.forwardMediaRequest(w, r, body, "phonon", "/v1/audio/speech")
		return
	}

	// 5. elevenlabs TTS (native adapter, voice in model or OpenAI voice field)
	if modelInfo.Provider == "elevenlabs" || modelInfo.Provider == "el" {
		h.forwardElevenLabsTTS(w, r, body, modelInfo, req.Input, req.Voice, req.ResponseFormat)
		return
	}

	// 5b. fish-audio TTS (native adapter: model id in a header, voice as
	// reference_id, synthesis at the base URL itself — the generic funnel
	// would append /v1/audio/speech to a URL that already ends in /v1/tts).
	if modelInfo.Provider == "fish-audio" || modelInfo.Provider == "fish" {
		h.forwardFishTTS(w, r, body, modelInfo, req.Input, req.Voice, req.ResponseFormat)
		return
	}

	// 5c. Gemini TTS (native generateContent model: AUDIO parts +
	// speech_config voice; the generic funnel dialled
	// …/openai/v1/audio/speech, which Google answers 404).
	if providers.ResolveAlias(modelInfo.Provider) == "gemini" {
		h.forwardGeminiTTS(w, r, modelInfo, req.Input, req.Voice, req.ResponseFormat)
		return
	}

	// 5c. xai TTS (native Grok wire: voice_id + output_format.codec, not
	// the OpenAI speech body) — port of open-sse/handlers/ttsProviders/xai.js.
	if modelInfo.Provider == "xai" {
		h.forwardXAITTS(w, r, body, modelInfo, req.Input, req.Voice, req.ResponseFormat)
		return
	}

	// 6. Default OpenAI-compatible TTS
	h.forwardMediaRequest(w, r, body, "tts-1", "/v1/audio/speech")
}

func (h *MediaHandler) trackTTSUsage(provider, model string) {
	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Model:     model,
		Provider:  provider,
		Status:    "ok",
	}, h.Repo)
}

func (h *MediaHandler) writeTTSResponse(w http.ResponseWriter, r *http.Request, reqFormat string, audio []byte, mimeType, ext string) {
	isJSON := reqFormat == "json" || r.URL.Query().Get("response_format") == "json"
	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		jsonBytes, _ := json.Marshal(map[string]any{
			"format": ext,
			"audio":  base64.StdEncoding.EncodeToString(audio),
		})
		_, _ = w.Write(jsonBytes)
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"speech.%s\"", ext))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

func (h *MediaHandler) forwardNvidiaTTS(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, input, voice, respFmt string) {
	preferredConnID := r.Header.Get("x-connection-id")
	if preferredConnID == "" {
		preferredConnID = r.Header.Get("x-provider-connection-id")
	}
	if preferredConnID == "" {
		preferredConnID = modelInfo.ConnectionID
	}
	// Upstream parity (tts.js credential loop): rotate accounts, lock failures.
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
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "nvidia", preferredConnID, excludeIDs, modelInfo.Model)
		if err != nil || connData == nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: nvidia")
			return
		}
		if _, seen := tried[conn.ID]; seen {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: nvidia")
			return
		}
		tried[conn.ID] = struct{}{}
		status, msg, retryable, written := h.tryNvidiaTTSConn(w, r, body, modelInfo, input, voice, respFmt, conn, connData)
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

func (h *MediaHandler) tryNvidiaTTSConn(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, input, voice, respFmt string, conn *models.ProviderConnection, connData *chat.ConnectionData) (int, string, bool, bool) {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return http.StatusUnauthorized, "no API key found for nvidia", true, false
	}

	modelID := strings.Split(modelInfo.Model, "/")[0]
	if modelID == "" {
		modelID = "fastpitch"
	}
	voiceID := voice
	if voiceID == "" || voiceID == "alloy" {
		parts := strings.Split(modelInfo.Model, "/")
		if len(parts) > 1 {
			voiceID = parts[1]
		} else {
			voiceID = "default"
		}
	}

	payload := map[string]any{
		"input": map[string]string{
			"text": input,
		},
		"voice": voiceID,
		"model": modelID,
	}
	payloadBytes, _ := json.Marshal(payload)

	targetURL := nvidiaTTSURL(h.ChatH, connData)
	req, err := handlerutil.NewOutboundRequest(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return http.StatusInternalServerError, "failed to create nvidia tts request", false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return http.StatusBadGateway, clientErr.Error(), false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return http.StatusBadGateway, "nvidia tts request failed: " + err.Error(), true, false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		errText := strings.TrimSpace(string(errBytes))
		if errText == "" {
			errText = resp.Status
		}
		log.Warn("media", "nvidia tts upstream error", "status", resp.StatusCode, "body", errText)
		if h.Repo != nil {
			backoff := h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
			if classification := providers.ClassifyError(resp.StatusCode, errText, backoff, errBytes); classification.ShouldFallback {
				cooldownSec := max(classification.CooldownMs/1000, 1)
				if !handlerutil.IsProbeContext(r.Context()) {
					_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, modelInfo.Model, cooldownSec, classification.NewBackoffLevel)
				}
				return resp.StatusCode, errText, true, false
			}
		}
		return resp.StatusCode, errText, false, false
	}

	const ttsForwardMaxResponse = 32 << 20 // 32MB, the audio lanes' ceiling
	audioBytes, err := io.ReadAll(io.LimitReader(resp.Body, ttsForwardMaxResponse+1))
	if err != nil {
		return http.StatusBadGateway, "failed to read nvidia audio response", true, false
	}
	if len(audioBytes) > ttsForwardMaxResponse {
		return http.StatusBadGateway, "nvidia audio response exceeded size limit", true, false
	}

	if h.Repo != nil {
		h.Repo.UpdateConnectionLastUsed(conn.ID)
		h.clearMediaAccountStateOnSuccess(r, conn.ID, modelInfo.Model)
	}
	h.trackTTSUsage("nvidia", modelInfo.Model)
	h.writeTTSResponse(w, r, respFmt, audioBytes, "audio/wav", "wav")
	return 0, "", false, true
}

// nvidiaTTSURL honors provider/connection base URL overrides (upstream
// genericFormats nvidia uses cfg.baseUrl); falls back to NVIDIA NIM cloud.
func nvidiaTTSURL(chatH *chat.ChatHandler, connData *chat.ConnectionData) string {
	if connData != nil && connData.BaseURL != "" {
		return strings.TrimRight(connData.BaseURL, "/")
	}
	if cfg, err := chatH.GetProviderConfig("nvidia", connData); err == nil && cfg != nil && cfg.BaseURL != "" {
		return strings.TrimRight(cfg.BaseURL, "/")
	}
	return "https://integrate.api.nvidia.com/v1/audio/speech"
}
