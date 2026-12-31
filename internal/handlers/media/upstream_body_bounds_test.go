package media

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/models"
)

func TestUpstreamBodyBounds_MediaLanesRejectOversizedResponses(t *testing.T) {
	const testCap int64 = 128
	oversized := bytes.Repeat([]byte("A"), int(testCap+32))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(oversized)
	}))
	defer ts.Close()

	origMusic := elevenLabsMusicMaxResponse
	origNvidia := nvidiaTTSMaxResponse
	origSearch := antigravitySearchMaxResponse
	elevenLabsMusicMaxResponse = testCap
	nvidiaTTSMaxResponse = testCap
	antigravitySearchMaxResponse = testCap
	t.Cleanup(func() {
		elevenLabsMusicMaxResponse = origMusic
		nvidiaTTSMaxResponse = origNvidia
		antigravitySearchMaxResponse = origSearch
	})

	chatH := &chat.ChatHandler{Client: ts.Client()}
	h := &MediaHandler{ChatH: chatH}
	conn := &models.ProviderConnection{ID: "conn-bounds-test"}
	connData := &chat.ConnectionData{APIKey: "test-key", BaseURL: ts.URL}

	t.Run("elevenlabs music", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/music", nil)
		status, msg, retryable, ok := h.tryElevenLabsMusicConn(
			rec, req, []byte(`{}`), []byte(`{}`), &MusicGenerationRequest{}, "music", conn, connData,
		)
		if ok || retryable || status != http.StatusBadGateway || !strings.Contains(msg, "exceeded size limit") {
			t.Fatalf("tryElevenLabsMusicConn() = (%d, %q, retryable=%v, ok=%v), want 502 size limit error", status, msg, retryable, ok)
		}
	})

	t.Run("nvidia tts", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
		status, msg, retryable, ok := h.tryNvidiaTTSConn(
			rec, req, []byte(`{}`), &chat.ModelInfo{Model: "fastpitch/default"}, "hello", "alloy", "wav", conn, connData,
		)
		if ok || retryable || status != http.StatusBadGateway || !strings.Contains(msg, "exceeded size limit") {
			t.Fatalf("tryNvidiaTTSConn() = (%d, %q, retryable=%v, ok=%v), want 502 size limit error", status, msg, retryable, ok)
		}
	})
}
