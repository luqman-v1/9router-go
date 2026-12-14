package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/usagetracker"
)

// xAI file transcription, ported from upstream sttCore.js transcribeXai
// (daba1e00): multipart with the model part first and the file part last,
// posted to the provider's fixed base URL. The generic OpenAI-compatible
// rebuild cannot serve it - the wire shape is the native one.

const (
	xaiSTTDefaultURL   = "https://api.x.ai/v1/stt"
	xaiSTTMaxResponse  = 4 << 20
	xaiSTTTimeout      = 60 * time.Second
	xaiSTTFailedMsg    = "xAI transcription request failed"
	xaiSTTNoTranscript = "xAI did not return a transcript"
)

// xaiSTTParams are the vendor fields forwarded upstream, in upstream's
// append order; keyterm and redact repeat.
var xaiSTTRepeatable = map[string]bool{"keyterm": true, "redact": true}

var xaiSTTParams = []string{
	"language", "format", "multichannel", "channels", "diarize",
	"filler_words", "vad_threshold", "show_redacted_text", "keyterm", "redact",
}

var xaiSTTFormats = map[string]bool{"json": true, "text": true, "verbose_json": true}

// xaiSTTClientErrors end the request instead of burning the remaining
// accounts (upstream stt.js: 400/413/415/422/504).
var xaiSTTClientErrors = map[int]bool{400: true, 413: true, 415: true, 422: true, 504: true}

type xaiSTTError struct {
	status  int
	message string
}

func (e *xaiSTTError) Error() string { return e.message }

func xaiSTTFailure(status int, message string) error {
	return &xaiSTTError{status: status, message: message}
}

type xaiSTTForm struct {
	responseFormat string
	values         map[string][]string
	timestamps     []string
	file           []byte
	filename       string
	fileType       string
}

// parseXaiSTTForm reads the multipart body once. Unknown fields are dropped
// (upstream rebuilds its own FormData from the known keys); duplicate
// non-repeatable fields are a client error.
func parseXaiSTTForm(body []byte, contentType string) (*xaiSTTForm, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return nil, xaiSTTFailure(http.StatusBadRequest, "expected multipart/form-data")
	}
	form := &xaiSTTForm{responseFormat: "json"}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, xaiSTTFailure(http.StatusBadRequest, "malformed multipart body")
		}
		name := p.FormName()
		switch {
		case name == "file":
			form.file, err = io.ReadAll(p)
			if err != nil {
				return nil, xaiSTTFailure(http.StatusBadRequest, "malformed multipart body")
			}
			form.filename = p.FileName()
			form.fileType = p.Header.Get("Content-Type")
		case name == "timestamp_granularities" || name == "timestamp_granularities[]":
			value, _ := io.ReadAll(io.LimitReader(p, 1<<20))
			form.timestamps = append(form.timestamps, strings.TrimSpace(string(value)))
		case name == "response_format":
			value, _ := io.ReadAll(io.LimitReader(p, 1<<20))
			form.responseFormat = strings.TrimSpace(string(value))
		case name == "stream":
			value, _ := io.ReadAll(io.LimitReader(p, 1<<20))
			if form.values == nil {
				form.values = map[string][]string{}
			}
			form.values["stream"] = []string{strings.TrimSpace(string(value))}
		case xaiSTTRepeatable[name] || containsString(xaiSTTParams, name):
			value, _ := io.ReadAll(io.LimitReader(p, 1<<20))
			if form.values == nil {
				form.values = map[string][]string{}
			}
			form.values[name] = append(form.values[name], string(value))
		}
	}
	if form.filename == "" {
		form.filename = "audio.wav"
	}
	return form, nil
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// validateXaiSTTForm applies the vendor contract (upstream transcribeXai).
func validateXaiSTTForm(form *xaiSTTForm) error {
	if !xaiSTTFormats[form.responseFormat] {
		return xaiSTTFailure(http.StatusBadRequest, "xAI file transcription supports json, text, and verbose_json without streaming")
	}
	if values := form.values["stream"]; len(values) == 1 && values[0] == "true" {
		return xaiSTTFailure(http.StatusBadRequest, "xAI file transcription supports json, text, and verbose_json without streaming")
	}
	for _, value := range form.timestamps {
		if value != "word" {
			return xaiSTTFailure(http.StatusBadRequest, "xAI file transcription supports word timestamps")
		}
	}
	for _, key := range xaiSTTParams {
		values := form.values[key]
		if len(values) == 0 {
			continue
		}
		if !xaiSTTRepeatable[key] && len(values) > 1 {
			return xaiSTTFailure(http.StatusBadRequest, fmt.Sprintf("Invalid xAI transcription parameter: %s", key))
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return xaiSTTFailure(http.StatusBadRequest, fmt.Sprintf("Invalid xAI transcription parameter: %s", key))
			}
		}
	}
	if len(form.file) == 0 {
		return xaiSTTFailure(http.StatusBadRequest, "Expected a non-empty audio file")
	}
	if len(form.file) > codexMaxAudioBytes {
		return xaiSTTFailure(http.StatusRequestEntityTooLarge, "Audio exceeds 25 MiB")
	}
	return nil
}

// handleXaiSTT rotates xAI accounts like the codex lane; client errors end
// the request because they say nothing about the account's health.
func (h *MediaHandler) handleXaiSTT(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	pinned := preferredMediaConnID(r, modelInfo)
	usePinned := pinned != ""
	excludeIDs := []string{}
	var lastErr error
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "xai", pinned, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil {
			if lastErr != nil {
				return lastErr
			}
			return fmt.Errorf("no active connection for xai: %w", err)
		}
		attemptErr := h.tryXaiSTTConn(w, r, body, modelInfo, conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		var stErr *xaiSTTError
		if usePinned || r.Context().Err() != nil {
			return lastErr
		}
		if errors.As(attemptErr, &stErr) && xaiSTTClientErrors[stErr.status] {
			return attemptErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryXaiSTTConn(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo, conn *models.ProviderConnection, connData *chat.ConnectionData) error {
	apiKey := chat.ExtractAPIKey(connData)
	if apiKey == "" {
		return xaiSTTFailure(http.StatusUnauthorized, "no API key found for xai")
	}

	form, err := parseXaiSTTForm(body, r.Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	if err := validateXaiSTTForm(form); err != nil {
		return err
	}

	resp, err := h.postXaiTranscribe(r.Context(), connData, apiKey, modelInfo.Model, form)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, xaiSTTMaxResponse+1))
	if err != nil {
		return xaiSTTFailure(http.StatusBadGateway, xaiSTTFailedMsg)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if len(respBody) > xaiSTTMaxResponse {
			respBody = respBody[:xaiSTTMaxResponse]
		}
		status := resp.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		h.lockXaiSTTAccount(r, resp.StatusCode, respBody, conn, modelInfo)
		return xaiSTTFailure(status, xaiSTTFailedMsg)
	}

	var data map[string]any
	if json.Unmarshal(respBody, &data) != nil {
		return xaiSTTFailure(http.StatusBadGateway, xaiSTTNoTranscript)
	}
	text, ok := data["text"].(string)
	if !ok {
		return xaiSTTFailure(http.StatusBadGateway, xaiSTTNoTranscript)
	}

	h.finishXaiSTTConn(conn, modelInfo.Model)

	switch form.responseFormat {
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(text))
	case "verbose_json":
		if words, ok := data["words"].([]any); ok && len(words) > 0 {
			renamed := make([]any, 0, len(words))
			for _, item := range words {
				word, ok := item.(map[string]any)
				if !ok {
					renamed = append(renamed, item)
					continue
				}
				if label, ok := word["text"].(string); ok {
					word["word"] = label
				}
				renamed = append(renamed, word)
			}
			data["words"] = renamed
		}
		handlerutil.WriteJSON(w, http.StatusOK, data)
	default:
		handlerutil.WriteJSON(w, http.StatusOK, data)
	}
	return nil
}

// postXaiTranscribe sends the rebuilt multipart body upstream. The pooled
// client already carries the connection's proxy when one is set.
func (h *MediaHandler) postXaiTranscribe(ctx context.Context, connData *chat.ConnectionData, apiKey, model string, form *xaiSTTForm) (*http.Response, error) {
	boundary := "----9router-xai-stt"
	var payload bytes.Buffer
	writePart := func(name, value string) {
		fmt.Fprintf(&payload, "--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n", boundary, name, value)
	}
	writePart("model", model)
	for _, key := range xaiSTTParams {
		for _, value := range form.values[key] {
			writePart(key, value)
		}
	}
	fileType := form.fileType
	if fileType == "" {
		fileType = "application/octet-stream"
	}
	fmt.Fprintf(&payload, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n", boundary, form.filename, fileType)
	payload.Write(form.file)
	payload.WriteString("\r\n--" + boundary + "--\r\n")

	ctx, cancel := context.WithTimeout(ctx, xaiSTTTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, xaiSTTURL(h.ChatH, connData), bytes.NewReader(payload.Bytes()))
	if err != nil {
		return nil, xaiSTTFailure(http.StatusBadGateway, xaiSTTFailedMsg)
	}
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
	httpReq.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	httpReq.Header.Set("Content-Length", fmt.Sprint(payload.Len()))

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return nil, clientErr
	}
	client = guardMediaRedirects(client)
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, xaiSTTFailure(http.StatusBadGateway, xaiSTTFailedMsg)
	}
	return resp, nil
}

func xaiSTTURL(chatH *chat.ChatHandler, connData *chat.ConnectionData) string {
	if connData != nil && strings.TrimSpace(connData.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(connData.BaseURL), "/")
	}
	if cfg, err := chatH.GetProviderConfig("xai", connData); err == nil && cfg != nil && cfg.STTURL != "" {
		return strings.TrimRight(cfg.STTURL, "/")
	}
	return xaiSTTDefaultURL
}

// lockXaiSTTAccount cools an account down on a fallback-eligible failure,
// exactly like the codex STT lane does; client errors never reach here.
func (h *MediaHandler) lockXaiSTTAccount(r *http.Request, status int, respBody []byte, conn *models.ProviderConnection, modelInfo *chat.ModelInfo) {
	if h.Repo == nil || conn == nil || xaiSTTClientErrors[status] || handlerutil.IsProbeContext(r.Context()) {
		return
	}
	log.Warn("media", "xai stt upstream error", "status", status, "body", string(respBody[:min(300, len(respBody))]))
	if classification := providers.ClassifyError(status, string(respBody), h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID), respBody); classification.ShouldFallback {
		cooldownSec := max(classification.CooldownMs/1000, 1)
		_ = h.Repo.LockConnectionModel(r.Context(), conn.ID, modelInfo.Model, cooldownSec, classification.NewBackoffLevel)
	}
}

func (h *MediaHandler) finishXaiSTTConn(conn *models.ProviderConnection, model string) {
	if h.Repo != nil && conn != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	usagetracker.GetTracker().PushRecent(usagetracker.RecentRequest{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Model:     model,
		Provider:  "xai",
		Status:    "ok",
	}, h.Repo)
}
