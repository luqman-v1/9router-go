package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
	json "encoding/json/v2"
)

// TestFetchElevenLabsModels_LiveCatalogAndCache: the live catalog is fetched
// once per key and served from the 24h cache afterwards.
func TestFetchElevenLabsModels_LiveCatalogAndCache(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("xi-api-key") != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"model_id":"eleven_v3","name":"Eleven v3","can_do_text_to_speech":true},{"model_id":"eleven_turbo_v2_5","name":"Turbo v2.5","description":"fast","can_do_text_to_speech":true},{"model_id":"scribe_v1","name":"Scribe","can_do_text_to_speech":false},{"model_id":"eleven_alpha","name":"Alpha","can_do_text_to_speech":true,"requires_alpha_access":true},{"model_id":"","name":"skipped"}]}`))
	}))
	defer srv.Close()

	origURL := elevenLabsModelsURL
	elevenLabsModelsURL = srv.URL
	t.Cleanup(func() {
		elevenLabsModelsURL = origURL
		elevenLabsModelCacheMu.Lock()
		delete(elevenLabsModelCache, "test-key")
		elevenLabsModelCacheMu.Unlock()
	})

	models, err := fetchElevenLabsModels(http.DefaultClient, context.Background(), "test-key")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2 (non-TTS, alpha-gated and empty ids skipped): %v", len(models), models)
	}
	for _, m := range models {
		if m["id"] == "scribe_v1" || m["id"] == "eleven_alpha" {
			t.Errorf("filter leaked %v", m)
		}
	}
	if models[0]["id"] != "eleven_v3" || models[0]["name"] != "Eleven v3" || models[0]["kind"] != "tts" {
		t.Errorf("model[0] = %v", models[0])
	}
	// Second call must hit the cache, not the server.
	if _, err := fetchElevenLabsModels(http.DefaultClient, context.Background(), "test-key"); err != nil {
		t.Fatalf("cached fetch: %v", err)
	}
	if calls != 1 {
		t.Errorf("upstream called %d times, want 1 (24h cache)", calls)
	}
	// A different key is a different cache entry.
	if _, err := fetchElevenLabsModels(http.DefaultClient, context.Background(), "other-key"); err == nil {
		t.Errorf("other-key without stub should still fetch (server accepts any key here) — cache must not collide")
	}
}

func TestFetchElevenLabsModels_NoKey(t *testing.T) {
	if _, err := fetchElevenLabsModels(http.DefaultClient, context.Background(), ""); err == nil {
		t.Fatal("expected an error without an API key")
	}
}

// TestFetchElevenLabsModels_CacheExpiry: an entry older than the TTL refetches.
func TestFetchElevenLabsModels_CacheExpiry(t *testing.T) {
	elevenLabsModelCacheMu.Lock()
	elevenLabsModelCache["stale-key"] = elevenLabsModelCacheEntry{
		models: []map[string]any{{"id": "old"}},
		time:   time.Now().Add(-25 * time.Hour),
	}
	elevenLabsModelCacheMu.Unlock()
	t.Cleanup(func() {
		elevenLabsModelCacheMu.Lock()
		delete(elevenLabsModelCache, "stale-key")
		elevenLabsModelCacheMu.Unlock()
	})
	// Point at a dead URL: an expired entry must refetch (and fail), proving
	// the stale entry was not served.
	origURL := elevenLabsModelsURL
	elevenLabsModelsURL = "http://127.0.0.1:1/unreachable"
	t.Cleanup(func() { elevenLabsModelsURL = origURL })
	if _, err := fetchElevenLabsModels(http.DefaultClient, context.Background(), "stale-key"); err == nil {
		t.Fatal("expired cache entry must refetch, not serve the stale models")
	}
}

// TestHandleElevenLabsTTSModels_StaticFallback: with no key configured the
// route answers the builtin catalog, never an error (upstream route.js).
func TestHandleElevenLabsTTSModels_StaticFallback(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	h := newTestMediaHandler(db.NewRepo(database))

	req := httptest.NewRequest(http.MethodGet, "/api/media-providers/tts/elevenlabs/models", nil)
	rec := httptest.NewRecorder()
	h.HandleElevenLabsTTSModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Models []map[string]any `json:"models"`
		Source string           `json:"source"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body: %v", err)
	}
	if out.Source != "static" {
		t.Errorf("source = %q, want static", out.Source)
	}
	sawTTS := false
	for _, m := range out.Models {
		if m["kind"] != "tts" {
			t.Errorf("static fallback leaked kind %v", m["kind"])
		} else {
			sawTTS = true
		}
	}
	if !sawTTS {
		t.Error("static fallback returned no tts models")
	}
}
