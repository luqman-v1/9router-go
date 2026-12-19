package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// TestResolveLiveCatalog_PublishesTheProvidersOwnWindow is the red-first proof
// for the OmniRoute context-window contract (src/lib/contextWindowResolver.ts).
// The reconciler exists "so the real window wins in getModelContextLimit": it
// captures the window each model's provider declares by /models discovery and
// pins it ahead of the catalog, because a static table can only guess from the
// model family.
//
// On origin/main this fails: the feed's numbers reach /v1/models (the listing
// fills a gap from them) but nothing publishes them into the capability chain,
// so GetCapabilitiesDetailForModel — what the request path and the published
// capabilities block read — still answers the substring table's family guess.
func TestResolveLiveCatalog_PublishesTheProvidersOwnWindow(t *testing.T) {
	resetLiveCatalog(t)

	// A model the registry snapshot predates: the feed REPLACES the static
	// catalog for exactly these, and the only answer the substring table has
	// for a *qwen* id is the 131072/8192 family guess.
	const model = "qwen/qwen9-future"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[
			{"id":"` + model + `","name":"Qwen9 Future","context_length":1000000,"top_provider":{"max_completion_tokens":32768}}
		]}`))
	}))
	defer srv.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()

	conn := &models.ProviderConnection{ID: "conn-nous-live", Provider: "nous", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "sk-nous", BaseURL: srv.URL + "/v1/chat/completions"}

	// Cache-only divergence: discovery moved to the refresh path; seed the
	// cache there (publishing happens at store time) before resolving.
	if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "nous"); len(discovered) == 0 {
		t.Fatal("refresh discovered no models")
	}
	got := h.resolveLiveCatalog(context.Background(), conn, connData, "nous")
	if len(got) != 1 || got[0].ContextLength != 1000000 {
		t.Fatalf("resolved %v, want the feed's 1000000 declaration", idsOf(got))
	}

	caps := providers.GetCapabilitiesDetailForModel("nous", model)
	if caps.ContextWindow != 1000000 {
		t.Fatalf("contextWindow = %d, want the provider's own 1000000: the feed must reach the capability chain, not only the listing", caps.ContextWindow)
	}
	if caps.MaxOutput != 32768 {
		t.Fatalf("maxOutput = %d, want the provider's own 32768", caps.MaxOutput)
	}
}

// TestResolveLiveCatalog_DropsAWindowTheFeedStoppedStating pins the reconciler's
// self-heal half: when the feed shrinks, the model it stopped listing loses its
// pin and the static chain answers again.
func TestResolveLiveCatalog_DropsAWindowTheFeedStoppedStating(t *testing.T) {
	resetLiveCatalog(t)
	t.Cleanup(providers.ClearLiveProviderTokenLimits)

	const model = "qwen/qwen9-future"
	const replacement = "qwen/qwen9-flash"
	body := `{"object":"list","data":[
		{"id":"` + model + `","name":"Qwen9 Future","context_length":1000000,"top_provider":{"max_completion_tokens":32768}}
	]}`
	shrunk := `{"object":"list","data":[
		{"id":"` + replacement + `","name":"Qwen9 Flash","context_length":512000,"top_provider":{"max_completion_tokens":32768}}
	]}`

	feed := func(payload string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload))
		}
	}
	resolve := func(payload string) {
		srv := httptest.NewServer(http.HandlerFunc(feed(payload)))
		defer srv.Close()
		// The cache key is per credential, not per feed URL, so the second pass
		// would otherwise be answered from the first pass's cached catalog.
		// Cache-only divergence: also drop the KV persistence layer the
		// cache-only resolve falls back to.
		liveCatalogStore.mu.Lock()
		liveCatalogStore.entries = make(map[string]liveCatalogEntry)
		liveCatalogStore.mu.Unlock()
		database, cleanup := setupChatTestDB(t)
		defer cleanup()
		if _, err := database.Exec(`DELETE FROM kv WHERE scope='liveCatalogs'`); err != nil {
			t.Fatalf("clear persisted catalogs: %v", err)
		}
		h := NewChatHandler(db.NewRepo(database))
		h.Client = srv.Client()
		conn := &models.ProviderConnection{ID: "conn-nous-live", Provider: "nous", IsActive: 1}
		connData := &shared.ConnectionData{APIKey: "sk-nous", BaseURL: srv.URL + "/v1/chat/completions"}
		if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "nous"); len(discovered) == 0 {
			t.Fatal("refresh discovered no models")
		}
		h.resolveLiveCatalog(context.Background(), conn, connData, "nous")
	}

	resolve(body)
	if got := providers.GetCapabilitiesDetailForModel("nous", model).ContextWindow; got != 1000000 {
		t.Fatalf("first pass contextWindow = %d, want the provider's own 1000000", got)
	}

	resolve(shrunk)
	if got := providers.GetCapabilitiesDetailForModel("nous", model).ContextWindow; got == 1000000 {
		t.Fatalf("contextWindow = %d, want the static chain's answer once the feed stopped listing the model", got)
	}
	if got := providers.GetCapabilitiesDetailForModel("nous", replacement).ContextWindow; got != 512000 {
		t.Fatalf("replacement contextWindow = %d, want the provider's own 512000", got)
	}
}

// TestResolveLiveCatalog_DoesNotPublishAnEntryWithoutLimits pins the filter: an
// entry the feed lists without stating any window publishes nothing, so the
// static chain keeps answering it rather than being pinned to a zero.
func TestResolveLiveCatalog_DoesNotPublishAnEntryWithoutLimits(t *testing.T) {
	resetLiveCatalog(t)
	t.Cleanup(providers.ClearLiveProviderTokenLimits)

	const model = "qwen/qwen9-future"
	const bare = "qwen/qwen9-bare"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[
			{"id":"` + model + `","name":"Qwen9 Future","context_length":1000000,"top_provider":{"max_completion_tokens":32768}},
			{"id":"` + bare + `","name":"No Limits"}
		]}`))
	}))
	defer srv.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()

	conn := &models.ProviderConnection{ID: "conn-nous-live", Provider: "nous", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "sk-nous", BaseURL: srv.URL + "/v1/chat/completions"}
	// Cache-only divergence: discovery moved to the refresh path; seed the
	// cache there (publishing happens at store time) before resolving.
	if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "nous"); len(discovered) == 0 {
		t.Fatal("refresh discovered no models")
	}
	got := h.resolveLiveCatalog(context.Background(), conn, connData, "nous")
	if len(got) != 2 {
		t.Fatalf("resolved %v, want both feed entries", idsOf(got))
	}
	if caps := providers.GetCapabilitiesDetailForModel("nous", model); caps.ContextWindow != 1000000 {
		t.Fatalf("declared contextWindow = %d, want the provider's own 1000000", caps.ContextWindow)
	}
	if caps := providers.GetCapabilitiesDetailForModel("nous", bare); caps.ContextWindow == 0 {
		t.Fatal("the bare entry published a zero window")
	}
}
