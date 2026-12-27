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

// TestCodebuddyLiveCaps pins issue #3121 (upstream decolua/9router da8c56684):
// the CodeBuddy product-config payload, fetched with the connection's own
// credentials, overrides the frozen caps snapshot (caps_tables.go codebuddy-cn,
// captured 2026-09-30) for every model id the feed lists, and a failed fetch
// keeps the snapshot. The config URL rides an env hook so this file compiles
// unchanged on a tree without the overlay — there the refresh no-ops and the
// first assertion fails with the snapshot numbers, which is the behavioral red.
func TestCodebuddyLiveCaps(t *testing.T) {
	t.Run("fixture overrides snapshot", func(t *testing.T) {
		providers.ClearLiveProviderTokenLimits()
		t.Cleanup(providers.ClearLiveProviderTokenLimits)

		var gotAuth, gotProduct string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v3/config" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			gotAuth = r.Header.Get("Authorization")
			gotProduct = r.Header.Get("X-Product")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"models":[` +
				`{"id":"default"},` +
				`{"id":"glm-5.2","name":"GLM-5.2","supportsToolCall":true,"supportsImages":true,` +
				`"supportsReasoning":true,"reasoning":{"canDisableThinking":false},` +
				`"maxInputTokens":1234567,"maxOutputTokens":654321}]}}`))
		}))
		defer srv.Close()
		t.Setenv("CODEBUDDY_CN_CONFIG_URL", srv.URL+"/v3/config")

		database, cleanup := setupChatTestDB(t)
		defer cleanup()
		h := NewChatHandler(db.NewRepo(database))
		h.Client = srv.Client()

		conn := &models.ProviderConnection{ID: "conn-codebuddy-live", Provider: "codebuddy-cn", IsActive: 1}
		connData := &shared.ConnectionData{APIKey: "fixture-codebuddy-key"}

		discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "codebuddy-cn")

		// The overlay must answer through the resolved-caps entry point the
		// /v1/models chain consults (GetCapabilitiesDetailForModel step 2).
		detail := providers.GetCapabilitiesDetailForModel("codebuddy-cn", "glm-5.2")
		if detail.ContextWindow != 1234567 || detail.MaxOutput != 654321 {
			t.Fatalf("live caps = (%d, %d), want the product-config (1234567, 654321) over the frozen snapshot", detail.ContextWindow, detail.MaxOutput)
		}
		if len(discovered) == 0 {
			t.Fatal("product-config refresh discovered no models")
		}
		if gotAuth != "Bearer fixture-codebuddy-key" {
			t.Errorf("config Authorization = %q, want the connection bearer", gotAuth)
		}
		if gotProduct != "SaaS" {
			t.Errorf("config X-Product = %q, want SaaS", gotProduct)
		}
		for _, m := range discovered {
			if m.ID == "default" {
				t.Errorf("non-chat id %q published as a model: %+v", m.ID, m)
			}
		}
	})

	t.Run("failed fetch keeps snapshot", func(t *testing.T) {
		providers.ClearLiveProviderTokenLimits()
		t.Cleanup(providers.ClearLiveProviderTokenLimits)
		t.Setenv("CODEBUDDY_CN_CONFIG_URL", "http://127.0.0.1:1/v3/config")

		database, cleanup := setupChatTestDB(t)
		defer cleanup()
		h := NewChatHandler(db.NewRepo(database))

		conn := &models.ProviderConnection{ID: "conn-codebuddy-dead", Provider: "codebuddy-cn", IsActive: 1}
		connData := &shared.ConnectionData{APIKey: "fixture-codebuddy-key"}

		if discovered := h.fetchAndStoreLiveCatalog(context.Background(), conn, connData, "codebuddy-cn"); len(discovered) != 0 {
			t.Fatalf("dead config discovered %d models, want none", len(discovered))
		}
		detail := providers.GetCapabilitiesDetailForModel("codebuddy-cn", "glm-5.2")
		if detail.ContextWindow != 1000000 || detail.MaxOutput != 131072 {
			t.Fatalf("caps after failed fetch = (%d, %d), want the untouched snapshot (1000000, 131072)", detail.ContextWindow, detail.MaxOutput)
		}
	})
}
