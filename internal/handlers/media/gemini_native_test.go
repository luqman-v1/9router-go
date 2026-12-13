package media

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
)

// Regression coverage for the Gemini media 404s: every stored baseUrl
// spelling must resolve to the native …/v1beta root (image/TTS/STT) or the
// OpenAI-compatible …/v1beta/openai/embeddings lane, with the x-goog-api-key
// header. Before this fix a bare-host or /v1 base dialled /models/… or
// /v1/models/…, TTS/STT dialled …/openai/v1/audio/…, and the native lane sent
// Bearer — Google answers those spellings 404/401 where the correct spelling
// answers the invalid-key 400 (probed live against the production host).

func TestGeminiNativeBaseNormalization(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"registry chat base", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "https://generativelanguage.googleapis.com/v1beta"},
		{"bare host", "https://generativelanguage.googleapis.com", "https://generativelanguage.googleapis.com/v1beta"},
		{"slash v1", "https://generativelanguage.googleapis.com/v1", "https://generativelanguage.googleapis.com/v1beta"},
		{"slash v1beta", "https://generativelanguage.googleapis.com/v1beta", "https://generativelanguage.googleapis.com/v1beta"},
		{"v1beta openai", "https://generativelanguage.googleapis.com/v1beta/openai", "https://generativelanguage.googleapis.com/v1beta"},
		{"v1beta chat completions (chat-lane completed)", "https://generativelanguage.googleapis.com/v1beta/chat/completions", "https://generativelanguage.googleapis.com/v1beta"},
		{"v1 chat completions (chat-lane completed)", "https://generativelanguage.googleapis.com/v1/chat/completions", "https://generativelanguage.googleapis.com/v1beta"},
		{"embeddings stored", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings", "https://generativelanguage.googleapis.com/v1beta"},
		{"trailing slash", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions/", "https://generativelanguage.googleapis.com/v1beta"},
		{"empty", "", ""},
		{"relay prefix kept", "https://relay.example.com/proxy/v1beta/openai/chat/completions", "https://relay.example.com/proxy/v1beta"},
		{"relay version forced to v1beta", "https://relay.example.com/v1/chat/completions", "https://relay.example.com/v1beta"},
		{"relay bare host", "https://relay.example.com", "https://relay.example.com/v1beta"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := geminiNativeBase(tc.in); got != tc.want {
				t.Errorf("geminiNativeBase(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestGeminiOpenAIEmbeddingsURLNormalization(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"registry chat base", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings"},
		{"bare host", "https://generativelanguage.googleapis.com", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings"},
		{"slash v1", "https://generativelanguage.googleapis.com/v1", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings"},
		{"embeddings stored (no doubling)", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings", "https://generativelanguage.googleapis.com/v1beta/openai/embeddings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := geminiOpenAIEmbeddingsURL(tc.in); got != tc.want {
				t.Errorf("geminiOpenAIEmbeddingsURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestGeminiTTSHelpers(t *testing.T) {
	if got := geminiTTSVoice("Kore", "gemini-2.5-flash-preview-tts"); got != "Kore" {
		t.Errorf("voice = %q, want Kore", got)
	}
	if got := geminiTTSVoice("alloy", "gemini-2.5-flash-preview-tts"); got != geminiTTSDefaultVoice {
		t.Errorf("alloy voice = %q, want default %q", got, geminiTTSDefaultVoice)
	}
	if got := geminiTTSVoice("", "gemini-2.5-flash-preview-tts/Puck"); got != "Puck" {
		t.Errorf("model-segment voice = %q, want Puck", got)
	}
	if got := geminiTTSModelID("gemini-2.5-flash-preview-tts/Puck"); got != "gemini-2.5-flash-preview-tts" {
		t.Errorf("model id = %q", got)
	}
	payload, err := geminiTTSPayload("hello", "Kore")
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	gen, _ := body["generationConfig"].(map[string]any)
	if gen == nil {
		t.Fatalf("no generationConfig in %s", payload)
	}
	if mods, _ := gen["responseModalities"].([]any); len(mods) != 1 || mods[0] != "AUDIO" {
		t.Errorf("responseModalities = %v, want [AUDIO]", gen["responseModalities"])
	}
	sc, _ := gen["speech_config"].(map[string]any)
	vc, _ := sc["voice_config"].(map[string]any)
	pvc, _ := vc["prebuilt_voice_config"].(map[string]any)
	if pvc["voice_name"] != "Kore" {
		t.Errorf("voice_name = %v, want Kore (%s)", pvc["voice_name"], payload)
	}
}

func TestHandleGeminiImage_NativePathFromHostOnlyBase(t *testing.T) {
	var gotPath, gotKey, gotBearer string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		gotBearer = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedGeminiConn(t, database, "conn-gm-host", "key-host", upstream.URL, 1)
	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gemini/gemini-3.1-flash-image-preview","prompt":"a cat"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1beta/models/gemini-3.1-flash-image-preview:generateContent" {
		t.Errorf("upstream path = %q, want /v1beta/models/gemini-3.1-flash-image-preview:generateContent", gotPath)
	}
	if gotKey != "key-host" {
		t.Errorf("x-goog-api-key = %q, want key-host", gotKey)
	}
	if gotBearer != "" {
		t.Errorf("Authorization = %q, want empty on the native lane", gotBearer)
	}
}

func TestHandleGeminiTTS_NativeLane(t *testing.T) {
	var gotPath, gotKey string
	var gotBody []byte
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		gotBody = b
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// "hello" base64 = aGVsbG8=
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"aGVsbG8="}}]}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedGeminiConn(t, database, "conn-gm-tts", "key-tts", upstream.URL+"/v1beta/openai/chat/completions", 1)
	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"gemini/gemini-2.5-flash-preview-tts","input":"hello world","voice":"Kore"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "hello" {
		t.Errorf("body = %q, want decoded audio %q", rec.Body.String(), "hello")
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1beta/models/gemini-2.5-flash-preview-tts:generateContent" {
		t.Errorf("upstream path = %q, want /v1beta/models/gemini-2.5-flash-preview-tts:generateContent", gotPath)
	}
	if gotKey != "key-tts" {
		t.Errorf("x-goog-api-key = %q, want key-tts", gotKey)
	}
	var sent map[string]any
	if err := json.Unmarshal(gotBody, &sent); err != nil {
		t.Fatalf("upstream body not JSON: %v (%s)", err, gotBody)
	}
	gen, _ := sent["generationConfig"].(map[string]any)
	sc, _ := gen["speech_config"].(map[string]any)
	vc, _ := sc["voice_config"].(map[string]any)
	pvc, _ := vc["prebuilt_voice_config"].(map[string]any)
	if pvc["voice_name"] != "Kore" {
		t.Errorf("voice_name = %v, want Kore", pvc["voice_name"])
	}
}

func TestHandleGeminiSTT_NativeLane(t *testing.T) {
	var gotPath, gotKey string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hello transcript"}]}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedGeminiConn(t, database, "conn-gm-stt", "key-stt", upstream.URL, 1)
	handler := newTestMediaHandler(repo)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", "gemini/gemini-2.5-flash")
	_ = mw.WriteField("response_format", "json")
	fw, _ := mw.CreateFormFile("file", "speech.wav")
	_, _ = fw.Write([]byte("fakewavbytes"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.HandleAudioTranscriptions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "hello transcript") {
		t.Errorf("body = %q, want transcript", rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Errorf("upstream path = %q, want /v1beta/models/gemini-2.5-flash:generateContent", gotPath)
	}
	if gotKey != "key-stt" {
		t.Errorf("x-goog-api-key = %q, want key-stt", gotKey)
	}
}

func TestHandleGeminiEmbeddings_SpellingsReachCorrectLane(t *testing.T) {
	for _, tc := range []struct {
		name    string
		baseSuf string
	}{
		{"host only", ""},
		{"slash v1", "/v1"},
		{"already embeddings (no doubling)", "/v1beta/openai/embeddings"},
		{"registry chat base", "/v1beta/openai/chat/completions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var mu sync.Mutex
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				gotPath = r.URL.Path
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-004","usage":{"prompt_tokens":1,"total_tokens":1}}`))
			}))
			defer upstream.Close()

			database, cleanup := setupEmbeddingsTestDB(t)
			defer cleanup()
			repo := db.NewRepo(database)
			connJSON, _ := json.Marshal(map[string]any{"apiKey": "gemini-key", "baseUrl": upstream.URL + tc.baseSuf})
			if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
				('conn-gemini-sp', 'gemini', 'apikey', 'Gemini Spelling', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connJSON)); err != nil {
				t.Fatalf("seed: %v", err)
			}
			handler := newTestMediaHandler(repo)

			req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"gemini/text-embedding-004","input":"hi"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.HandleEmbeddings(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if gotPath != "/v1beta/openai/embeddings" {
				t.Errorf("upstream path = %q, want /v1beta/openai/embeddings", gotPath)
			}
		})
	}
}
