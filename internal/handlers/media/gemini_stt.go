package media

import (
	"bytes"
	"encoding/base64"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/usagetracker"
)

// Gemini STT on the whole-file REST path: the audio goes up as an inlineData
// part of a generateContent request and the transcript comes back as the
// first text part. This is the non-realtime counterpart of the Live socket
// lane (gemini_live_stt.go); dispatch reaches it for every Gemini STT model
// that carries no Live transport marker. The generic forward dialled the
// OpenAI multipart route (…/openai/v1/audio/transcriptions), which Google
// answers 404 — the same invalid key on the native route answers the
// invalid-key 400.

// The non-retryable refusal marker (antigravityNonRetryableError, declared in
// antigravity_image.go) marks an upstream refusal every account would meet
// identically (a 400 on the payload), so the rotation loop stops instead of
// spending every connection on the same answer.

// handleGeminiSTT transcribes one audio file through the native REST lane.
func (h *MediaHandler) handleGeminiSTT(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	audio, audioContentType, model, form, err := parseLiveSTTForm(body, r.Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	if len(audio) == 0 {
		return fmt.Errorf("missing required field: file")
	}
	filename := form["file_name"]
	if filename == "" {
		filename = form["filename"]
	}
	if model == "" {
		model = modelInfo.Model
	}
	if model == "" || model == "gemini" || model == "stt" {
		model = "gemini-2.5-flash"
	}
	// The multipart field carries the client spelling (gemini/<model>); the
	// native route addresses the bare model id.
	model = stripGeminiProviderPrefix(model)
	mimeType := strings.TrimSpace(audioContentType)
	if mimeType == "" {
		mimeType = detectAudioMime(filename)
	}

	pinned := modelInfo.ConnectionID
	if pinned == "" {
		pinned = imagePinnedConnectionID(r)
	}
	usePinned := pinned != ""
	excludeIDs := []string{}
	var lastErr error
	for {
		if r.Context().Err() != nil {
			if lastErr != nil {
				return lastErr
			}
			return r.Context().Err()
		}
		conn, connData, connErr := h.ChatH.GetBestConnectionWithContext(r.Context(), "gemini", pinned, excludeIDs, model)
		if connErr != nil || conn == nil || connData == nil {
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("no active connection for gemini: %w", connErr)
		}
		attemptErr := h.tryGeminiSTTConn(w, r, audio, mimeType, model, form["language"], form["prompt"], form["response_format"], conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		var nonRetryable *antigravityNonRetryableError
		if usePinned || errors.As(attemptErr, &nonRetryable) || r.Context().Err() != nil {
			return lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryGeminiSTTConn(w http.ResponseWriter, r *http.Request, audio []byte, mimeType, model, language, prompt, responseFormat string, conn *models.ProviderConnection, connData *chat.ConnectionData) error {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return fmt.Errorf("no API key found for gemini connection %s", conn.ID)
	}
	providerCfg, err := h.ChatH.GetProviderConfig("gemini", connData)
	if err != nil {
		return fmt.Errorf("get gemini config: %w", err)
	}
	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return clientErr
	}

	instruction := "Generate an accurate transcript of the speech in this audio. Return only the transcribed text, with no preamble, markdown code blocks, or commentary."
	if prompt != "" {
		instruction = prompt
	}
	if language != "" {
		instruction += " Language: " + language + "."
	}

	payload, err := json.Marshal(map[string]any{
		"contents": []any{map[string]any{
			"role": "user",
			"parts": []any{
				map[string]string{"text": instruction},
				map[string]any{"inlineData": map[string]string{
					"mimeType": mimeType,
					"data":     base64.StdEncoding.EncodeToString(audio),
				}},
			},
		}},
		"generationConfig": map[string]any{"temperature": 0.0},
	})
	if err != nil {
		return fmt.Errorf("build gemini stt request: %w", err)
	}

	baseURL := geminiNativeBaseFrom(connData.BaseURL, providerCfg.BaseURL)
	targetURL := fmt.Sprintf("%s/models/%s:generateContent", baseURL, url.PathEscape(model))

	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	setGeminiNativeAuth(httpReq.Header, apiKey)

	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("gemini stt request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		errText := string(respBody[:min(500, len(respBody))])
		log.Warn("media", "gemini stt upstream error", "status", resp.StatusCode, "body", errText)
		backoff := 0
		if h.Repo != nil {
			backoff = h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
		}
		classification := providers.ClassifyError(resp.StatusCode, errText, backoff, respBody)
		if classification.ShouldFallback && h.Repo != nil && !handlerutil.IsProbeContext(r.Context()) {
			cooldownSec := max(classification.CooldownMs/1000, 1)
			_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, model, cooldownSec, classification.NewBackoffLevel)
		}
		err := fmt.Errorf("gemini stt failed with status %d: %s", resp.StatusCode, string(respBody[:min(300, len(respBody))]))
		if !classification.ShouldFallback {
			return &antigravityNonRetryableError{err: err}
		}
		return err
	}

	var geminiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBody, &geminiResp); err != nil {
		return fmt.Errorf("unmarshal gemini stt response: %w", err)
	}
	var transcript string
	if len(geminiResp.Candidates) > 0 && len(geminiResp.Candidates[0].Content.Parts) > 0 {
		transcript = strings.TrimSpace(geminiResp.Candidates[0].Content.Parts[0].Text)
	}

	if responseFormat == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(transcript))
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		respJSON, _ := json.Marshal(map[string]any{"text": transcript})
		_, _ = w.Write(respJSON)
	}

	if h.Repo != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
		if !handlerutil.IsProbeContext(r.Context()) {
			_ = h.Repo.UnlockConnectionModel(r.Context(), conn.ID, model)
		}
	}
	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Model:     model,
		Provider:  "gemini",
		Status:    "ok",
	}, h.Repo)
	return nil
}
