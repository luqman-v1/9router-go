package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
)

// TestHandleGeminiLiveSTT_DecodesOnceAcrossRotation proves the upload is
// ffmpeg-decoded exactly once per request, before the account rotation loop,
// and that a raw-PCM upload never decodes (issue #2944).
func TestHandleGeminiLiveSTT_DecodesOnceAcrossRotation(t *testing.T) {
	var wsAttempts atomic.Int32
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		attempt := wsAttempts.Add(1)
		_, _, err = conn.ReadMessage() // setup
		if err != nil {
			return
		}
		sendFrame(t, conn, map[string]any{"setupComplete": map[string]any{}})
		if attempt == 1 {
			// First account fails after setup: the loop must rotate to the
			// second WITHOUT re-decoding the upload.
			return
		}
		// Second account: drain the audio, then answer with a transcript.
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			if ri, ok := frame["realtimeInput"].(map[string]any); ok {
				if end, _ := ri["audioStreamEnd"].(bool); end {
					sendFrame(t, conn, map[string]any{"serverContent": map[string]any{
						"inputTranscription": map[string]any{"text": "rotated"},
					}})
					sendFrame(t, conn, map[string]any{"serverContent": map[string]any{"turnComplete": true}})
					return
				}
			}
		}
	}))
	defer upstream.Close()

	database, cleanup := setupEmbeddingsTestDB(t)
	defer cleanup()
	seedJSONMediaConn(t, database, "conn-gl-1", "gemini", "key-1", upstream.URL, 1)
	seedJSONMediaConn(t, database, "conn-gl-2", "gemini", "key-2", upstream.URL, 2)
	h := newTestMediaHandler(db.NewRepo(database))

	previousBase, previousDecode := geminiLiveBase, geminiLiveDecodeAudio
	geminiLiveBase = "http://" + strings.TrimPrefix(upstream.URL, "http://") + "/v1beta/models"
	decodeCalls := 0
	geminiLiveDecodeAudio = func(_ context.Context, _ []byte, _ int) ([]byte, error) {
		decodeCalls++
		return bytes.Repeat([]byte{0x01, 0x02}, 1000), nil // 2000 bytes of fake PCM
	}
	t.Cleanup(func() { geminiLiveBase, geminiLiveDecodeAudio = previousBase, previousDecode })

	build := func(fileMime string, fileBytes []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="a.wav"`)
		hdr.Set("Content-Type", fileMime)
		part, _ := w.CreatePart(hdr)
		_, _ = part.Write(fileBytes)
		_ = w.WriteField("model", "gemini-2.5-flash-live")
		w.Close()
		req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", bytes.NewReader(buf.Bytes()))
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		if err := h.handleGeminiLiveSTT(rec, req, buf.Bytes(), &chat.ModelInfo{Provider: "gemini", Model: "gemini-2.5-flash-live"}); err != nil {
			t.Fatalf("handleGeminiLiveSTT: %v", err)
		}
		return rec
	}

	t.Run("container upload decodes once and rotates to the second account", func(t *testing.T) {
		decodeCalls = 0
		wsAttempts.Store(0)
		rec := build("audio/wav", []byte("fake container bytes"))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 after rotation, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "rotated") {
			t.Fatalf("transcript missing: %s", rec.Body.String())
		}
		if wsAttempts.Load() != 2 {
			t.Fatalf("expected 2 live session attempts, got %d", wsAttempts.Load())
		}
		if decodeCalls != 1 {
			t.Fatalf("expected exactly 1 ffmpeg decode per request, got %d", decodeCalls)
		}
	})

	t.Run("raw pcm upload never decodes", func(t *testing.T) {
		decodeCalls = 0
		wsAttempts.Store(0)
		pcm := bytes.Repeat([]byte{0x03, 0x04}, 500) // 1000 bytes, even
		rec := build(geminiLivePCMMime, pcm)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if decodeCalls != 0 {
			t.Fatalf("raw PCM upload must not decode, got %d decodes", decodeCalls)
		}
	})
}
