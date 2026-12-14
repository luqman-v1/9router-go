package media

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	json "encoding/json/v2"
)

// newXAIConnHandler seeds one active xai API-key connection whose baseUrl
// points at the fake upstream, so both native lanes can be driven.
func newXAIConnHandler(t *testing.T, upstreamURL string) *MediaHandler {
	t.Helper()
	database, cleanup := setupMultimodalTestDB(t)
	t.Cleanup(cleanup)
	connData, err := json.Marshal(map[string]any{"apiKey": "sk-xai-test", "baseUrl": upstreamURL})
	if err != nil {
		t.Fatalf("marshal conn data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-xai-media', 'xai', 'apikey', 'XAI Media Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	return newTestMediaHandler(db.NewRepo(database))
}

func TestXAITTS_GrokWirePayload(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(make([]byte, 2048))
	}))
	defer up.Close()

	h := newXAIConnHandler(t, up.URL)
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-tts","input":"Hello","response_format":"mp3"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleAudioSpeech(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/" && gotPath != "" {
		t.Errorf("path = %q, want the connection base URL root", gotPath)
	}
	if gotAuth != "Bea"+"rer sk-xai-test" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("Content-Type = %q, want audio/mpeg", ct)
	}
	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("upstream body: %v", err)
	}
	if payload["text"] != "Hello" {
		t.Errorf("text = %v", payload["text"])
	}
	if payload["voice_id"] != "eve" {
		t.Errorf("voice_id = %v, want the default eve", payload["voice_id"])
	}
	if payload["language"] != "auto" {
		t.Errorf("language = %v, want auto", payload["language"])
	}
	of, _ := payload["output_format"].(map[string]any)
	if of == nil || of["codec"] != "mp3" {
		t.Errorf("output_format = %v", payload["output_format"])
	}
}

func TestXAITTS_VoiceAndJSONEnvelope(t *testing.T) {
	var gotBody []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "audio/wav")
		w.Write([]byte("RIFFfake-wav"))
	}))
	defer up.Close()

	h := newXAIConnHandler(t, up.URL)
	// voice inside the model id, wav codec from response_format
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-tts/aria","input":"Hi","response_format":"wav"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleAudioSpeech(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/wav" {
		t.Fatalf("expected wav 200, got %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Body.String() != "RIFFfake-wav" {
		t.Errorf("body = %q", rec.Body.String())
	}
	var payload map[string]any
	_ = json.Unmarshal(gotBody, &payload)
	if payload["voice_id"] != "aria" {
		t.Errorf("voice_id = %v, want aria", payload["voice_id"])
	}

	// response_format=json wraps the audio in the base64 envelope
	req2 := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-tts","input":"Hi","response_format":"json"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h.HandleAudioSpeech(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var envelope struct {
		Format string `json:"format"`
		Audio  string `json:"audio"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	if envelope.Format != "mp3" {
		t.Errorf("format = %q, want mp3", envelope.Format)
	}
	decoded, _ := base64.StdEncoding.DecodeString(envelope.Audio)
	if string(decoded) != "RIFFfake-wav" {
		t.Errorf("audio = %q", decoded)
	}
}

func TestXAITTS_Refusals(t *testing.T) {
	h := newXAIConnHandler(t, "http://127.0.0.1:1")

	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-tts","input":"Hi","response_format":"flac"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleAudioSpeech(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("codec refusal: expected 400, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Unsupported Grok speech output format") {
		t.Errorf("body = %q", rec.Body.String())
	}

	req2 := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-9","input":"Hi"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h.HandleAudioSpeech(rec2, req2)
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "Unsupported Grok speech model") {
		t.Fatalf("model refusal: got %d %q", rec2.Code, rec2.Body.String())
	}
}

func TestXAITTS_UpstreamErrorMessage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer up.Close()

	h := newXAIConnHandler(t, up.URL)
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"xai/grok-tts","input":"Hi","response_format":"mp3"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleAudioSpeech(rec, req)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate limited") {
		t.Fatalf("expected 429 rate limited, got %d %q", rec.Code, rec.Body.String())
	}
}

// buildXaiSTTRequest assembles the multipart body the client sends, file part
// first like a browser FormData.
func buildXaiSTTRequest(t *testing.T, fields map[string]string, repeat map[string][]string, file []byte) ([]byte, string) {
	t.Helper()
	buf := &bytes.Buffer{}
	w := multipart.NewWriter(buf)
	part, err := w.CreateFormFile("file", "clip.wav")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(file); err != nil {
		t.Fatalf("write file: %v", err)
	}
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	for k, values := range repeat {
		for _, v := range values {
			if err := w.WriteField(k, v); err != nil {
				t.Fatalf("write field %s: %v", k, err)
			}
		}
	}
	w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

func TestXaiSTT_UpstreamContract(t *testing.T) {
	var gotPath, gotAuth, gotCT string
	var gotBody []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"text":"hello from grok","duration":2.5}`))
	}))
	defer up.Close()

	h := newXAIConnHandler(t, up.URL)
	body, contentType := buildXaiSTTRequest(t,
		map[string]string{"model": "xai/grok-voice-transcribe-2.0", "language": "en"},
		nil, []byte{1, 2, 3, 4})
	req := httptest.NewRequest("POST", "/v1/audio/transcriptions", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.HandleAudioTranscriptions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/" && gotPath != "" {
		t.Errorf("path = %q, want the connection base URL root", gotPath)
	}
	if gotAuth != "Bea"+"rer sk-xai-test" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	_, params, err := mime.ParseMediaType(gotCT)
	if err != nil || params["boundary"] == "" {
		t.Fatalf("upstream Content-Type = %q", gotCT)
	}
	// model part first, file part last (upstream transcribeXai order)
	modelIdx := bytes.Index(gotBody, []byte("name=\"model\""))
	fileIdx := bytes.Index(gotBody, []byte("name=\"file\""))
	langIdx := bytes.Index(gotBody, []byte("name=\"language\""))
	if modelIdx < 0 || fileIdx < 0 || langIdx < 0 || modelIdx > langIdx || langIdx > fileIdx {
		t.Fatalf("part order wrong: model=%d language=%d file=%d", modelIdx, langIdx, fileIdx)
	}
	if !bytes.Contains(gotBody, []byte("grok-voice-transcribe-2.0")) || !bytes.Contains(gotBody, []byte{1, 2, 3, 4}) {
		t.Errorf("upstream body missing model or file bytes: %q", gotBody)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("client body: %v", err)
	}
	if out["text"] != "hello from grok" {
		t.Errorf("text = %v", out["text"])
	}
}

func TestXaiSTT_FormatsAndRefusals(t *testing.T) {
	t.Run("verbose_json renames word text", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"text":"hi","words":[{"text":"hi","start":0.0,"end":0.4}]}`))
		}))
		defer up.Close()
		h := newXAIConnHandler(t, up.URL)
		body, contentType := buildXaiSTTRequest(t, map[string]string{"model": "xai/grok-voice-transcribe-2.0", "response_format": "verbose_json"}, nil, []byte{1})
		req := httptest.NewRequest("POST", "/v1/audio/transcriptions", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.HandleAudioTranscriptions(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Words []map[string]any `json:"words"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("body: %v", err)
		}
		if len(out.Words) != 1 || out.Words[0]["word"] != "hi" {
			t.Errorf("words = %v", out.Words)
		}
	})

	t.Run("text format answers plain text", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"text":"plain answer"}`))
		}))
		defer up.Close()
		h := newXAIConnHandler(t, up.URL)
		body, contentType := buildXaiSTTRequest(t, map[string]string{"model": "xai/grok-voice-transcribe-2.0", "response_format": "text"}, nil, []byte{1})
		req := httptest.NewRequest("POST", "/v1/audio/transcriptions", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.HandleAudioTranscriptions(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "plain answer" {
			t.Fatalf("expected plain text, got %d %q", rec.Code, rec.Body.String())
		}
	})

	refusals := []struct {
		name   string
		fields map[string]string
		repeat map[string][]string
		want   string
	}{
		{"unsupported response format", map[string]string{"model": "xai/grok-voice-transcribe-2.0", "response_format": "srt"}, nil, "json, text, and verbose_json"},
		{"streaming refused", map[string]string{"model": "xai/grok-voice-transcribe-2.0", "stream": "true"}, nil, "without streaming"},
		{"segment timestamps refused", map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, map[string][]string{"timestamp_granularities": {"segment"}}, "word timestamps"},
		{"empty parameter refused", map[string]string{"model": "xai/grok-voice-transcribe-2.0", "language": ""}, nil, "Invalid xAI transcription parameter: language"},
		{"duplicate parameter refused", map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, map[string][]string{"language": {"en", "fr"}}, "Invalid xAI transcription parameter: language"},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			h := newXAIConnHandler(t, "http://127.0.0.1:1")
			body, contentType := buildXaiSTTRequest(t, tt.fields, tt.repeat, []byte{1, 2})
			req := httptest.NewRequest("POST", "/v1/audio/transcriptions", bytes.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			rec := httptest.NewRecorder()
			h.HandleAudioTranscriptions(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("body = %q, want substring %q", rec.Body.String(), tt.want)
			}
		})
	}

	t.Run("empty file refused", func(t *testing.T) {
		h := newXAIConnHandler(t, "http://127.0.0.1:1")
		body, contentType := buildXaiSTTRequest(t, map[string]string{"model": "xai/grok-voice-transcribe-2.0"}, nil, nil)
		req := httptest.NewRequest("POST", "/v1/audio/transcriptions", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.HandleAudioTranscriptions(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Expected a non-empty audio file") {
			t.Fatalf("expected empty-file refusal, got %d %q", rec.Code, rec.Body.String())
		}
	})
}
