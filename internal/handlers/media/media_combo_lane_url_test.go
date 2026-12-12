package media

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// A combo member served by the generic forwarder must use the same URL as the
// direct connection lane. A registry BaseURL already ends in /v1, so appending
// the gateway's /v1 route again produced /v1/v1/audio/speech.
func TestHandleAudioSpeechComboUsesNormalizedLaneURL(t *testing.T) {
	var mu sync.Mutex
	var path string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	original := providers.KnownProviders["openai"]
	cfg := original
	cfg.BaseURL = upstream.URL + "/v1"
	cfg.TTSURL = ""
	providers.KnownProviders["openai"] = cfg
	defer func() { providers.KnownProviders["openai"] = original }()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS combos (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		kind TEXT,
		models TEXT NOT NULL,
		strategy TEXT DEFAULT 'fallback',
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL,
		matchRules TEXT DEFAULT '',
		customPrompt TEXT DEFAULT ''
	)`); err != nil {
		t.Fatalf("create combos table: %v", err)
	}

	data, _ := json.Marshal(map[string]any{"apiKey": "sk-test"})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-tts', 'openai', 'apikey', 'OpenAI Test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	repo := db.NewRepo(database)
	if err := repo.CreateCombo("tts-combo", "tts-combo", "audioSpeech", `["openai/tts-1"]`, "fallback", ""); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	handler := newTestMediaHandler(repo)
	req := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(`{"model":"tts-combo","input":"hello"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleAudioSpeech(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	got := path
	mu.Unlock()
	if want := "/v1/audio/speech"; got != want {
		t.Fatalf("combo forwarded to %q, want %q", got, want)
	}
}

func TestMediaForwardURLPrefersDedicatedLaneURL(t *testing.T) {
	cfg := &providers.ProviderConfig{
		BaseURL:  "https://api.example.com/v1",
		ImageURL: "https://image.example.com/v1/images/generations",
		TTSURL:   "https://tts.example.com/v1/audio/speech",
		STTURL:   "https://stt.example.com/v1/audio/transcriptions",
	}

	if got, want := mediaForwardURL(cfg, nil, "/v1/images/generations"), cfg.ImageURL; got != want {
		t.Errorf("image URL = %q, want %q", got, want)
	}
	if got, want := mediaForwardURL(cfg, nil, "/v1/audio/speech"), cfg.TTSURL; got != want {
		t.Errorf("tts URL = %q, want %q", got, want)
	}
	if got, want := mediaForwardURL(cfg, nil, "/v1/audio/transcriptions"), cfg.STTURL; got != want {
		t.Errorf("stt URL = %q, want %q", got, want)
	}
}
