package media

import (
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// seedStaleSpeechAccount writes a speech-only connection carrying the
// account-scoped state a failed attempt leaves: status=error plus the
// lastError the dashboard renders as "unavailable". No live cooldown and no
// model lock — a served request has to clear the markers itself, which is the
// bookkeeping these lanes used to skip.
func seedStaleSpeechAccount(t *testing.T, database *sql.DB, connID, provider, baseURL string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"apiKey":     "test-key-" + connID,
		"baseUrl":    baseURL,
		"status":     "error",
		"lastError":  map[string]any{"status": 429, "message": "temporarily unavailable"},
		"testStatus": "unavailable",
	})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', 'speech test', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		connID, provider, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// The ElevenLabs synthesis lane is the last speech lane that only stamped
// lastUsed on success (upstream decolua/9router#688441c9), so a stale
// unavailable marker a previous failure wrote outlived a served request.
func TestElevenLabsTTS_ClearsUnavailableStateOnSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(make([]byte, 2048))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedStaleSpeechAccount(t, database, "conn-el-tts", "elevenlabs", upstream.URL)
	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(
		`{"model":"elevenlabs/eleven_v4","input":"hello","voice":"voice123","response_format":"mp3"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rateLimited, hasLastError, statusError := ttsConnState(t, database, "conn-el-tts")
	if rateLimited || hasLastError || statusError {
		t.Errorf("account state survived a served ElevenLabs request: rateLimited=%v lastError=%v status=error:%v",
			rateLimited, hasLastError, statusError)
	}
}

// MiMo synthesizes over the chat-completions contract and writes the response
// itself in two shapes (raw audio and the response_format=json envelope), so
// both success branches must clear the same state.
func TestMiMoSpeech_ClearsUnavailableStateOnSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"audio":{"data":"UklGRg==","format":"wav"}}}]}`))
	}))
	defer upstream.Close()

	for _, tc := range []struct {
		name string
		body string
	}{
		{"raw", `{"model":"xiaomi-mimo/mimo-v2.5-tts","input":"hi"}`},
		{"json", `{"model":"xiaomi-mimo/mimo-v2.5-tts","input":"hi","response_format":"json"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, cleanup := setupMultimodalTestDB(t)
			defer cleanup()
			connID := "conn-mimo-" + tc.name
			seedStaleSpeechAccount(t, database, connID, "xiaomi-mimo", upstream.URL)
			handler := newTestMediaHandler(db.NewRepo(database))

			req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.HandleAudioSpeech(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			rateLimited, hasLastError, statusError := ttsConnState(t, database, connID)
			if rateLimited || hasLastError || statusError {
				t.Errorf("account state survived a served MiMo request: rateLimited=%v lastError=%v status=error:%v",
					rateLimited, hasLastError, statusError)
			}
		})
	}
}

// A failed attempt keeps the marker: the clear runs only on a served response.
func TestElevenLabsTTS_FailureKeepsUnavailableState(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":{"message":"upstream exploded"}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedStaleSpeechAccount(t, database, "conn-el-tts", "elevenlabs", upstream.URL)
	handler := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(
		`{"model":"elevenlabs/eleven_v4","input":"hello","voice":"voice123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)

	if rec.Code == http.StatusOK {
		t.Fatalf("expected a failure status, got 200")
	}
	_, hasLastError, statusError := ttsConnState(t, database, "conn-el-tts")
	if !hasLastError || !statusError {
		t.Errorf("a failed request cleared the marker: lastError=%v status=error:%v", hasLastError, statusError)
	}
}
