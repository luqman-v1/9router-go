package media

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// TestMiMoSpeech_EnforcesModelAccess pins the gate the mimo branch of
// /v1/audio/speech skipped: it leaves forwardTTSRequest behind, so a key whose
// allowlist excludes the mimo model must be refused before any upstream call,
// the same way every other TTS lane is gated in tts_forward.go.
func TestMiMoSpeech_EnforcesModelAccess(t *testing.T) {
	const mimoBody = `{"model":"xiaomi-mimo/mimo-v2.5-tts","input":"hello"}`
	const okMiMoJSON = `{"choices":[{"message":{"audio":{"data":"aGVsbG8=","format":"wav"}}}]}`

	postMiMo := func(handler *MediaHandler) *httptest.ResponseRecorder {
		req := requestWithAPIKey(httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(mimoBody)),
			&models.APIKey{ID: "key-restricted", Key: "***", IsActive: 1})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.HandleAudioSpeech(rec, req)
		return rec
	}
	newFixture := func(t *testing.T, upstreamURL string, allowed []string) *MediaHandler {
		t.Helper()
		database, cleanup := setupEmbeddingsTestDB(t)
		t.Cleanup(cleanup)
		seedJSONMediaConn(t, database, "conn-mimo-1", "xiaomi-mimo", "sk-mimo-1", upstreamURL+"/v1/chat/completions", 1)
		// The fixture schema in the media tests is the minimal one; the
		// allowlist table is part of the real core schema, so it is created
		// here.
		if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS api_key_model_access (
			api_key_id TEXT NOT NULL, model TEXT NOT NULL, created_at TEXT NOT NULL,
			PRIMARY KEY (api_key_id, model))`); err != nil {
			t.Fatalf("create allowlist table: %v", err)
		}
		repo := db.NewRepo(database)
		if err := repo.SetAllowedModels("key-restricted", allowed); err != nil {
			t.Fatalf("set allowlist: %v", err)
		}
		return newTestMediaHandler(repo)
	}
	newMiMoUpstream := func(t *testing.T, hits *int32) *httptest.Server {
		t.Helper()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(hits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(okMiMoJSON))
		}))
		t.Cleanup(upstream.Close)
		return upstream
	}

	t.Run("denied_model_is_refused_before_upstream", func(t *testing.T) {
		var hits int32
		upstream := newMiMoUpstream(t, &hits)
		handler := newFixture(t, upstream.URL, []string{"openai/some-other-model"})

		rec := postMiMo(handler)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("restricted key on mimo model: expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&hits); got != 0 {
			t.Errorf("denied request reached upstream %d time(s)", got)
		}
	})

	t.Run("allowed_model_still_reaches_upstream", func(t *testing.T) {
		var hits int32
		upstream := newMiMoUpstream(t, &hits)
		handler := newFixture(t, upstream.URL, []string{"xiaomi-mimo/mimo-v2.5-tts"})

		rec := postMiMo(handler)
		if rec.Code != http.StatusOK {
			t.Fatalf("allowed key on mimo model: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&hits); got != 1 {
			t.Errorf("allowed request upstream hits = %d, want 1", got)
		}
	})
}
