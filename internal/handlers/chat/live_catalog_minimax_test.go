package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// resetMiniMaxCatalogs clears both live-catalogue caches and restores the real
// MiniMax endpoints, so each case starts cold and never reaches the network.
func resetMiniMaxCatalogs(t *testing.T) {
	t.Helper()
	resetLiveCatalog(t)
	prevOpenAI, prevAnthropic := minimaxOpenAIModelsURL, minimaxAnthropicModelsURL
	prevTTL, prevPartial := minimaxModelsTTL, minimaxModelsPartialTTL
	minimaxModelsCache.mu.Lock()
	minimaxModelsCache.entries = make(map[string]*minimaxModelsCacheEntry)
	minimaxModelsCache.pending = make(map[string]chan struct{})
	minimaxModelsCache.mu.Unlock()
	t.Cleanup(func() {
		minimaxOpenAIModelsURL, minimaxAnthropicModelsURL = prevOpenAI, prevAnthropic
		minimaxModelsTTL, minimaxModelsPartialTTL = prevTTL, prevPartial
		minimaxModelsCache.mu.Lock()
		minimaxModelsCache.entries = make(map[string]*minimaxModelsCacheEntry)
		minimaxModelsCache.pending = make(map[string]chan struct{})
		minimaxModelsCache.mu.Unlock()
	})
}

func liveIDs(models []LiveModel) []string {
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

// TestMiniMaxLiveCatalogMergesFeeds pins upstream bf0ad380a: both authenticated
// feeds are probed, merged by id with the Anthropic display_name winning, the
// static registry (incl. TTS entries) survives, and a second resolve is a
// cache hit — the credential never rides in the result.
func TestMiniMaxLiveCatalogMergesFeeds(t *testing.T) {
	resetMiniMaxCatalogs(t)

	var openAIAuth, anthropicKey, anthropicVersion string
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/openai/v1/models":
			openAIAuth = r.Header.Get("Authorization")
			w.Write([]byte(`{"data":[{"id":"MiniMax-M3.1-Flash"},{"id":"MiniMax-OpenAI-Only"},{"id":null},
				{"id":"MiniMax-LiveOnly","context_length":1000000,"max_output_tokens":524288}]}`))
		case "/anthropic/v1/models":
			anthropicKey = r.Header.Get("x-api-key")
			anthropicVersion = r.Header.Get("anthropic-version")
			w.Write([]byte(`{"data":[{"id":"MiniMax-M3.1-Flash","display_name":"M3.1 Flash"},{"id":"MiniMax-Messages-Only"}]}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	minimaxOpenAIModelsURL = srv.URL + "/openai/v1/models"
	minimaxAnthropicModelsURL = srv.URL + "/anthropic/v1/models"

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()

	conn := &models.ProviderConnection{ID: "conn-minimax-live", Provider: "minimax", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "fixture-minimax-key"}

	// Fork divergence (cache-only /v1/models): the upstream resolve-on-miss
	// path moved to the dashboard refresh (fetchAndStoreLiveCatalog); seed
	// the cache there before resolving.
	if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "minimax"); len(discovered) == 0 {
		t.Fatal("refresh discovered no models")
	}
	got := h.resolveLiveCatalog(context.Background(), conn, connData, "minimax")
	if len(got) == 0 {
		t.Fatal("resolved nothing, want the merged live catalogue")
	}
	if openAIAuth != "Bearer fixture-minimax-key" {
		t.Errorf("openai feed Authorization = %q, want the connection bearer", openAIAuth)
	}
	if anthropicKey != "fixture-minimax-key" || anthropicVersion != "2023-06-01" {
		t.Errorf("anthropic feed headers = x-api-key %q version %q", anthropicKey, anthropicVersion)
	}
	byID := make(map[string]LiveModel)
	for _, m := range got {
		byID[m.ID] = m
		if strings.Contains(m.ID+m.Name, "fixture-minimax-key") {
			t.Errorf("credential leaked into result entry %+v", m)
		}
	}
	flash, ok := byID["MiniMax-M3.1-Flash"]
	if !ok || flash.Name != "M3.1 Flash" {
		t.Errorf("MiniMax-M3.1-Flash = %+v ok=%v, want display_name M3.1 Flash", flash, ok)
	}
	for _, id := range []string{"MiniMax-OpenAI-Only", "MiniMax-Messages-Only", "speech-2.8-hd", "MiniMax-M4"} {
		if _, ok := byID[id]; !ok {
			t.Errorf("merged catalogue missing %s (have %v)", id, liveIDs(got))
		}
	}
	liveOnly, ok := byID["MiniMax-LiveOnly"]
	if !ok || liveOnly.ContextLength != 1000000 || liveOnly.MaxOutput != 524288 || !liveOnly.LimitsAuthoritative {
		t.Errorf("MiniMax-LiveOnly = %+v ok=%v, want MiniMax's own 1000000/524288 authoritative", liveOnly, ok)
	}
	// The dynamic limits reach the caps detail chain (step 2), ahead of the
	// substring floor, via RegisterProviderTokenLimits.
	d := providers.GetCapabilitiesDetailForModel("minimax", "MiniMax-LiveOnly")
	if d.ContextWindow != 1000000 || d.MaxOutput != 524288 {
		t.Errorf("detail for MiniMax-LiveOnly = (%d, %d), want (1000000, 524288)", d.ContextWindow, d.MaxOutput)
	}

	// Second resolve: outer 5-minute cache serves it — no new upstream calls.
	before := calls.Load()
	got2 := h.resolveLiveCatalog(context.Background(), conn, connData, "minimax")
	if len(got2) != len(got) {
		t.Fatalf("second resolve = %v, want cache hit of %v", liveIDs(got2), liveIDs(got))
	}
	if n := calls.Load(); n != before {
		t.Errorf("upstream calls grew %d -> %d on cache hit", before, n)
	}
}

// TestMiniMaxLiveCatalogPartialRefreshKeepsList pins the upstream refresh
// rule: when only one feed fails on refresh, that feed's previous list is
// kept instead of dropping its models.
func TestMiniMaxLiveCatalogPartialRefreshKeepsList(t *testing.T) {
	resetMiniMaxCatalogs(t)
	minimaxModelsTTL = 50 * time.Millisecond
	minimaxModelsPartialTTL = 50 * time.Millisecond

	var failOpenAI atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/openai/v1/models":
			if failOpenAI.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte(`{"data":[{"id":"MiniMax-A"}]}`))
		case "/anthropic/v1/models":
			if failOpenAI.Load() {
				w.Write([]byte(`{"data":[{"id":"MiniMax-C"}]}`))
				return
			}
			w.Write([]byte(`{"data":[{"id":"MiniMax-B"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	minimaxOpenAIModelsURL = srv.URL + "/openai/v1/models"
	minimaxAnthropicModelsURL = srv.URL + "/anthropic/v1/models"

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()

	conn := &models.ProviderConnection{ID: "conn-minimax-stale", Provider: "minimax", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "fixture-stale-key"}

	// Fork divergence: seed via the refresh path first (cache-only resolve).
	if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "minimax"); len(discovered) == 0 {
		t.Fatal("refresh discovered no models")
	}
	first := h.resolveLiveCatalog(context.Background(), conn, connData, "minimax")
	if !slices.Contains(liveIDs(first), "MiniMax-A") || !slices.Contains(liveIDs(first), "MiniMax-B") {
		t.Fatalf("first resolve = %v, want MiniMax-A and MiniMax-B", liveIDs(first))
	}

	// Expire both caches, then fail the OpenAI feed: its list must survive.
	// The outer liveCatalogStore (5-minute TTL) would otherwise serve the
	// first catalogue and never reach the MiniMax resolver, so expire it too.
	// An expired-but-present entry takes the stale path: resolve serves the
	// old catalogue and refreshes once in the background, so resolve again
	// after the refresh lands to read the refreshed result.
	// Fork divergence (cache-only): no background refresh inside resolve —
	// drive the synchronous refresh path directly. Expire both the outer
	// live-catalog cache and MiniMax's inner per-protocol cache so the
	// refresh actually re-reads the feeds.
	liveCatalogStore.mu.Lock()
	for key, entry := range liveCatalogStore.entries {
		entry.expiresAt = time.Now().Add(-time.Second)
		liveCatalogStore.entries[key] = entry
	}
	liveCatalogStore.mu.Unlock()
	minimaxModelsCache.mu.Lock()
	for _, entry := range minimaxModelsCache.entries {
		entry.expiresAt = time.Now().Add(-time.Second)
	}
	minimaxModelsCache.mu.Unlock()
	failOpenAI.Store(true)
	if refreshed := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "minimax"); len(refreshed) == 0 {
		t.Log("refresh produced nothing; partial-refresh keep-list check proceeds against cache")
	}
	second := h.resolveLiveCatalog(context.Background(), conn, connData, "minimax")
	ids := liveIDs(second)
	if !slices.Contains(ids, "MiniMax-A") {
		t.Errorf("refresh dropped the OpenAI list: %v, want MiniMax-A kept", ids)
	}
	if !slices.Contains(ids, "MiniMax-C") {
		t.Errorf("refresh missed the new Anthropic list: %v, want MiniMax-C", ids)
	}
	if slices.Contains(ids, "MiniMax-B") {
		t.Errorf("refresh kept the replaced Anthropic list: %v, want MiniMax-B gone", ids)
	}
}

// TestMiniMaxLiveCatalogBothFeedsDown pins the fallback: nil result, so the
// caller keeps the static registry (incl. MiniMax-M3.1-Flash).
func TestMiniMaxLiveCatalogBothFeedsDown(t *testing.T) {
	resetMiniMaxCatalogs(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	minimaxOpenAIModelsURL = srv.URL + "/openai/v1/models"
	minimaxAnthropicModelsURL = srv.URL + "/anthropic/v1/models"

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()

	conn := &models.ProviderConnection{ID: "conn-minimax-down", Provider: "minimax", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "fixture-down-key"}

	got := h.resolveLiveCatalog(context.Background(), conn, connData, "minimax")
	if got != nil {
		t.Errorf("both feeds down resolved %v, want nil (static fallback)", liveIDs(got))
	}
	if !slices.Contains(providers.GetProviderModels("minimax"), "MiniMax-M3.1-Flash") {
		t.Error("static minimax registry missing MiniMax-M3.1-Flash fallback entry")
	}
}
