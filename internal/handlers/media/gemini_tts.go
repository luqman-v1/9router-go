package media

import (
	"bytes"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Gemini TTS is a native generateContent model, not an OpenAI audio/speech
// endpoint: the generic forward dialled …/openai/v1/audio/speech, which
// Google answers 404 under every credential. The native shape is the same
// contents/parts body the image lane speaks, with responseModalities AUDIO
// and the voice under generationConfig.speech_config, and audio back as an
// inlineData part. Vendor docs (ai.google.dev/gemini-api/docs/speech-
// generation): model gemini-2.5-flash-preview-tts, voice_name e.g. "Kore".

// geminiTTSDefaultVoice is the voice used when the client names none. Kore is
// the vendor's documented example voice and one of the catalog's prebuilt
// voices (gemini-tts-voices).
const geminiTTSDefaultVoice = "Kore"

// geminiTTSVoice resolves the prebuilt voice for one request: the OpenAI
// voice field wins unless it is a placeholder (alloy/default/empty), in which
// case the model id's voice segment (model/voice, the MiMo-style spelling) is
// honoured, then the default.
func geminiTTSVoice(voice, model string) string {
	v := strings.TrimSpace(voice)
	if v == "" || v == "alloy" || v == "default" {
		if _, after, ok := strings.Cut(model, "/"); ok && strings.TrimSpace(after) != "" {
			v = strings.TrimSpace(after)
		} else {
			v = geminiTTSDefaultVoice
		}
	}
	return v
}

// geminiTTSModelID strips a model/voice segment back to the bare model id the
// native route addresses.
func geminiTTSModelID(model string) string {
	if before, _, ok := strings.Cut(model, "/"); ok && before != "" {
		return before
	}
	return model
}

// geminiTTSPayload builds the native generateContent body for one utterance.
func geminiTTSPayload(input, voice string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"contents": []any{map[string]any{"parts": []any{map[string]string{"text": input}}}},
		"generationConfig": map[string]any{
			"responseModalities": []string{"AUDIO"},
			"speech_config": map[string]any{
				"voice_config": map[string]any{
					"prebuilt_voice_config": map[string]string{"voice_name": voice},
				},
			},
		},
	})
}

// geminiAudioFromGenerateContent extracts the audio bytes from a native
// generateContent response: candidates[].content.parts[].inlineData.
func geminiAudioFromGenerateContent(body []byte) ([]byte, string, error) {
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, "", err
	}
	for _, c := range parsed.Candidates {
		for _, p := range c.Content.Parts {
			if p.InlineData == nil || p.InlineData.Data == "" {
				continue
			}
			audio, err := base64.StdEncoding.DecodeString(p.InlineData.Data)
			if err != nil {
				return nil, "", fmt.Errorf("decode gemini audio: %w", err)
			}
			return audio, p.InlineData.MimeType, nil
		}
	}
	return nil, "", fmt.Errorf("gemini returned no audio")
}

// forwardGeminiTTS synthesizes speech through the native lane, rotating
// accounts on a classified fallback exactly like the Nvidia lane (upstream
// tts.js credential loop).
func (h *MediaHandler) forwardGeminiTTS(w http.ResponseWriter, r *http.Request, modelInfo *chat.ModelInfo, input, voice, respFmt string) {
	preferredConnID := preferredMediaConnID(r, modelInfo)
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
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "gemini", preferredConnID, excludeIDs, modelInfo.Model)
		if err != nil || connData == nil {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: gemini")
			return
		}
		if _, seen := tried[conn.ID]; seen {
			if lastStatus != 0 {
				handlerutil.WriteJSONError(w, lastStatus, lastMsg)
				return
			}
			handlerutil.WriteJSONError(w, http.StatusNotFound, "no active connections for provider: gemini")
			return
		}
		tried[conn.ID] = struct{}{}
		status, msg, retryable, written := h.tryGeminiTTSConn(w, r, modelInfo, input, voice, respFmt, conn, connData)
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

func (h *MediaHandler) tryGeminiTTSConn(w http.ResponseWriter, r *http.Request, modelInfo *chat.ModelInfo, input, voice, respFmt string, conn *models.ProviderConnection, connData *chat.ConnectionData) (int, string, bool, bool) {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return http.StatusUnauthorized, "no API key found for gemini", true, false
	}
	providerCfg, err := h.ChatH.GetProviderConfig("gemini", connData)
	if err != nil {
		return http.StatusInternalServerError, fmt.Sprintf("get gemini config: %v", err), false, false
	}

	modelID := geminiTTSModelID(modelInfo.Model)
	payload, err := geminiTTSPayload(input, geminiTTSVoice(voice, modelInfo.Model))
	if err != nil {
		return http.StatusInternalServerError, "build gemini tts request", false, false
	}

	baseURL := geminiNativeBaseFrom(connData.BaseURL, providerCfg.BaseURL)
	targetURL := fmt.Sprintf("%s/models/%s:generateContent", baseURL, url.PathEscape(modelID))

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return http.StatusInternalServerError, "failed to create gemini tts request", false, false
	}
	req.Header.Set("Content-Type", "application/json")
	setGeminiNativeAuth(req.Header, apiKey)

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return http.StatusBadGateway, clientErr.Error(), true, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return http.StatusBadGateway, "gemini tts request failed: " + err.Error(), r.Context().Err() == nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return http.StatusBadGateway, "read gemini tts response", r.Context().Err() == nil, false
	}
	if resp.StatusCode != http.StatusOK {
		errText := strings.TrimSpace(string(respBody[:min(500, len(respBody))]))
		if errText == "" {
			errText = resp.Status
		}
		log.Warn("media", "gemini tts upstream error", "status", resp.StatusCode, "body", errText)
		backoff := 0
		if h.Repo != nil {
			backoff = h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
		}
		classification := providers.ClassifyError(resp.StatusCode, errText, backoff, respBody)
		if classification.ShouldFallback && h.Repo != nil && !handlerutil.IsProbeContext(r.Context()) {
			cooldownSec := max(classification.CooldownMs/1000, 1)
			_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, modelInfo.Model, cooldownSec, classification.NewBackoffLevel)
		}
		return resp.StatusCode, errText, classification.ShouldFallback, false
	}

	audioBytes, mimeType, err := geminiAudioFromGenerateContent(respBody)
	if err != nil {
		return http.StatusBadGateway, err.Error(), false, false
	}
	ext := "wav"
	if m := strings.TrimPrefix(mimeType, "audio/"); mimeType != "" && m != mimeType && m != "" {
		ext = m
		if i := strings.Index(ext, ";"); i >= 0 {
			ext = strings.TrimSpace(ext[:i])
		}
	}

	if h.Repo != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
		h.clearMediaAccountStateOnSuccess(r, conn.ID, modelInfo.Model)
	}
	h.trackTTSUsage("gemini", modelInfo.Model)
	contentType := mimeType
	if contentType == "" {
		contentType = "audio/wav"
	}
	h.writeTTSResponse(w, r, respFmt, audioBytes, contentType, ext)
	return 0, "", false, true
}
