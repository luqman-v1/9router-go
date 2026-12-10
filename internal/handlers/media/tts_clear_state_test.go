package media

import (
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// seedStaleTTSAccount writes a TTS-only connection carrying the stale state a
// failed attempt leaves: the account-scoped error (status=error + lastError)
// and the dashboard's unavailable badge. A live account cooldown or a lock on
// the requested model is deliberately absent — the selector skips those rows
// outright, which is exactly why nothing ever cleared them for a TTS-only
// connection.
func seedStaleTTSAccount(t *testing.T, database *sql.DB, connID, baseURL string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"apiKey":     "nvapi-test",
		"baseUrl":    baseURL,
		"status":     "error",
		"lastError":  map[string]any{"status": 429, "message": "temporarily unavailable"},
		"testStatus": "unavailable",
	})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, 'nvidia', 'apikey', 'NVIDIA TTS', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, connID, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// ttsConnState reports the account-scoped state a served request must clear.
func ttsConnState(t *testing.T, database *sql.DB, connID string) (rateLimited, hasLastError, statusError bool) {
	t.Helper()
	var raw string
	if err := database.QueryRow("SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&raw); err != nil {
		t.Fatalf("read connection: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("parse connection data: %v", err)
	}
	if v, _ := data["rateLimitedUntil"].(string); v != "" {
		rateLimited = true
	}
	if _, ok := data["lastError"]; ok && data["lastError"] != nil {
		hasLastError = true
	}
	if v, _ := data["status"].(string); v == "error" {
		statusError = true
	}
	return
}

// A successful TTS request must clear the stale unavailable state a TTS-only
// connection carries (upstream decolua/9router#688441c9). The chat lane
// already did this on success; the media lanes only stamped lastUsed, so the
// connection kept showing unavailable with a stale error until an operator
// cleared it by hand.
func TestForwardNvidiaTTS_ClearsUnavailableStateOnSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFFfake-wav-bytes"))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedStaleTTSAccount(t, database, "conn-tts", upstream.URL)
	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(
		`{"model":"nvidia/fastpitch","input":"hello","voice":"alloy"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rateLimited, hasLastError, statusError := ttsConnState(t, database, "conn-tts")
	if rateLimited || hasLastError || statusError {
		t.Errorf("account-scoped state survived a served request: rateLimited=%v lastError=%v status=error:%v",
			rateLimited, hasLastError, statusError)
	}
}

// A probe must not clear production state: the lock belongs to a real failure
// and one click of Test would erase the backoff the operator relies on.
// lastUsed still runs — the probe really did reach the provider.
func TestForwardNvidiaTTS_ProbeDoesNotClearState(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFFfake-wav-bytes"))
	}))
	defer upstream.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedStaleTTSAccount(t, database, "conn-tts", upstream.URL)
	handler := newTestMediaHandler(repo)

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(
		`{"model":"nvidia/fastpitch","input":"hello","voice":"alloy"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(handlerutil.WithProbeContext(req.Context()))
	rec := httptest.NewRecorder()
	handler.HandleAudioSpeech(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	_, hasLastError, statusError := ttsConnState(t, database, "conn-tts")
	if !hasLastError || !statusError {
		t.Errorf("probe cleared production state: lastError=%v status=error:%v", hasLastError, statusError)
	}
}
