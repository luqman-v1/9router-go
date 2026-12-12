package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
		_, _ = w.Write([]byte(`{"models":[{"model_id":"eleven_v3","name":"Eleven v3"},{"model_id":"eleven_turbo_v2_5","name":"Turbo v2.5","description":"fast"},{"model_id":"","name":"skipped"}]}`))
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
		t.Fatalf("got %d models, want 2 (empty model_id skipped): %v", len(models), models)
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
