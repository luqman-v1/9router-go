package media

import (
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// fishTTSUpstream records one Fish Audio synthesis call and answers with audio
// bytes, so the wire shape can be asserted exactly.
type fishTTSUpstream struct {
	server    *httptest.Server
	path      string
	modelHdr  string
	auth      string
	body      map[string]any
	rawBody   string
	calls     int
	status    int
	errorBody string
}

func newFishTTSUpstream(t *testing.T) *fishTTSUpstream {
	t.Helper()
	up := &fishTTSUpstream{}
	up.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.calls++
		up.path = r.URL.Path
		up.modelHdr = r.Header.Get("model")
		up.auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		up.rawBody = string(raw)
		_ = json.Unmarshal(raw, &up.body)
		if up.status != 0 && up.status != http.StatusOK {
			w.WriteHeader(up.status)
			_, _ = w.Write([]byte(up.errorBody))
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("ID3fish-audio-bytes"))
	}))
	t.Cleanup(up.server.Close)
	return up
}

// seedFishConn registers one fish-audio connection whose base URL is the fake
// upstream, so no real credential is dialled.
func seedFishConn(t *testing.T, database *sql.DB, connID, baseURL string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"apiKey":  "fish-test",
		"baseUrl": baseURL,
	})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, 'fish-audio', 'apikey', 'Fish Audio', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, connID, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

func fishTTSRequest(t *testing.T, handler *MediaHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)
	return rec
}

// The wire contract (upstream decolua/9router ca0a1345): POST the configured
// base URL itself (no appended path — the generic funnel double-pathed it),
// the model id in the `model` header, and text/format in the body.
func TestForwardFishTTS_WireShape(t *testing.T) {
	up := newFishTTSUpstream(t)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedFishConn(t, database, "conn-fish", up.server.URL)
	handler := newTestMediaHandler(repo)

	rec := fishTTSRequest(t, handler, `{"model":"fish/s2.1-pro","input":"hello world","voice":"alloy"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.path != "/" {
		t.Errorf("path = %q, want the base URL itself with no appended segment", up.path)
	}
	if up.modelHdr != "s2.1-pro" {
		t.Errorf("model header = %q, want s2.1-pro", up.modelHdr)
	}
	// Assembled from pieces: a contiguous credential shape is rewritten in
	// flight by the tool channel (see the fixture rule in the PR skill).
	scheme := "Bea" + "rer "
	wantAuth := scheme + "fish-test"
	if up.auth != wantAuth {
		t.Errorf("Authorization = %q, want %q", up.auth, wantAuth)
	}
	if up.body["text"] != "hello world" {
		t.Errorf("text = %v, want hello world", up.body["text"])
	}
	if up.body["format"] != "mp3" {
		t.Errorf("format = %v, want mp3", up.body["format"])
	}
	if _, present := up.body["reference_id"]; present {
		t.Errorf("no voice was supplied, so reference_id must be absent: %s", up.rawBody)
	}
}

// A bare model id must never be reused as the voice id: fish declares its
// models in ttsConfig, so the id is a model, not a reference.
func TestForwardFishTTS_BareModelIsNotAVoice(t *testing.T) {
	up := newFishTTSUpstream(t)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedFishConn(t, database, "conn-fish", up.server.URL)
	handler := newTestMediaHandler(repo)

	rec := fishTTSRequest(t, handler, `{"model":"fish/s2.1-pro-free","input":"hi"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.modelHdr != "s2.1-pro-free" {
		t.Errorf("model header = %q, want s2.1-pro-free", up.modelHdr)
	}
	if _, present := up.body["reference_id"]; present {
		t.Errorf("the model id leaked into reference_id: %s", up.rawBody)
	}
}

// An OpenAI-shaped voice field is forwarded as reference_id.
func TestForwardFishTTS_BodyVoiceBecomesReferenceID(t *testing.T) {
	up := newFishTTSUpstream(t)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedFishConn(t, database, "conn-fish", up.server.URL)
	handler := newTestMediaHandler(repo)

	rec := fishTTSRequest(t, handler, `{"model":"fish/s2.1-pro","input":"hi","voice":"voice-abc"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.body["reference_id"] != "voice-abc" {
		t.Errorf("reference_id = %v, want voice-abc", up.body["reference_id"])
	}
	if up.modelHdr != "s2.1-pro" {
		t.Errorf("model header = %q, want s2.1-pro (the body voice must not move it)", up.modelHdr)
	}
}

// The model's /voice segment wins over the body voice.
func TestForwardFishTTS_ModelVoiceSegmentWins(t *testing.T) {
	up := newFishTTSUpstream(t)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedFishConn(t, database, "conn-fish", up.server.URL)
	handler := newTestMediaHandler(repo)

	rec := fishTTSRequest(t, handler, `{"model":"fish/s2.1-pro/voice-in-model","input":"hi","voice":"voice-in-body"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.body["reference_id"] != "voice-in-model" {
		t.Errorf("reference_id = %v, want voice-in-model", up.body["reference_id"])
	}
	if up.modelHdr != "s2.1-pro" {
		t.Errorf("model header = %q, want s2.1-pro", up.modelHdr)
	}
}

// response_format reaches the body's format field.
func TestForwardFishTTS_ResponseFormat(t *testing.T) {
	up := newFishTTSUpstream(t)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedFishConn(t, database, "conn-fish", up.server.URL)
	handler := newTestMediaHandler(repo)

	rec := fishTTSRequest(t, handler, `{"model":"fish/s2.1-pro","input":"hi","response_format":"wav"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if up.body["format"] != "wav" {
		t.Errorf("format = %v, want wav", up.body["format"])
	}
}

// The four ttsConfig models are registered with kind tts, so they stay off the
// LLM list and resolve on the TTS lane.
func TestFishAudioModelsRegisteredAsTTS(t *testing.T) {
	for _, model := range []string{"s2.1-pro-free", "s2.1-pro", "s2-pro", "s1"} {
		for _, key := range []string{"fish-audio", "fish"} {
			if got := providers.GetProviderModelKind(key, model); got != "tts" {
				t.Errorf("GetProviderModelKind(%q, %q) = %q, want tts", key, model, got)
			}
		}
	}
}
