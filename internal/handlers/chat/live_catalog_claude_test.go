package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
)

// The Claude Code OAuth connection (provider id "claude", the sk-ant-oat
// token) lists models through Anthropic's /v1/models with the OAuth bearer
// and the oauth-2025-04-20 beta header — upstream decolua/9router@43bc940e,
// whose `claude` entry replaced the previous x-api-key-only reading for that
// lane. The x-api-key `anthropic` lane is unchanged and keeps its own case.
func TestFetchClaudeLiveCatalog_OAuthBearer(t *testing.T) {
	var gotAuth, gotBeta, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBeta = r.Header.Get("anthropic-beta")
		gotVersion = r.Header.Get("anthropic-version")
		if key := r.Header.Get("x-api-key"); key != "" {
			t.Errorf("x-api-key present on the OAuth lane: %q", key)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"claude-opus-5","display_name":"Claude Opus 5"},
			{"id":"claude-haiku-4-5","display_name":"Claude Haiku 4.5"},
			{"id":"claude-fable-5"}
		]}`))
	}))
	defer srv.Close()

	h := &ChatHandler{Client: srv.Client()}
	conn := &models.ProviderConnection{ID: "conn-claude"}
	connData := &shared.ConnectionData{AccessToken: "sk-ant-oat-token"}

	// Point the package URL at the fake upstream for this call.
	orig := anthropicCatalogURL
	anthropicCatalogURL = srv.URL
	defer func() { anthropicCatalogURL = orig }()

	got := h.fetchClaudeLiveCatalog(context.Background(), conn, connData, connData.AccessToken)

	if gotAuth != "Bearer sk-ant-oat-token" {
		t.Errorf("Authorization = %q, want Bearer sk-ant-oat-token", gotAuth)
	}
	if gotBeta != "oauth-2025-04-20" {
		t.Errorf("anthropic-beta = %q, want oauth-2025-04-20", gotBeta)
	}
	if gotVersion != "2023-06-01" {
		t.Errorf("anthropic-version = %q, want 2023-06-01", gotVersion)
	}
	if len(got) != 3 || got[0].ID != "claude-opus-5" {
		t.Fatalf("models = %+v, want the three feed entries in order", got)
	}
}

func TestFetchClaudeLiveCatalog_NoToken(t *testing.T) {
	h := &ChatHandler{}
	conn := &models.ProviderConnection{ID: "conn-claude"}
	connData := &shared.ConnectionData{}
	if got := h.fetchClaudeLiveCatalog(context.Background(), conn, connData, ""); got != nil {
		t.Errorf("no token: got %+v, want nil (the static registry stays the answer)", got)
	}
}

// The x-api-key anthropic lane must NOT carry the OAuth beta header: the
// two lanes are distinct provider ids with distinct wire contracts.
func TestFetchAnthropicLiveCatalog_NoOAuthBeta(t *testing.T) {
	var gotBeta, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBeta = r.Header.Get("anthropic-beta")
		gotKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-5"}]}`))
	}))
	defer srv.Close()

	h := &ChatHandler{Client: srv.Client()}
	conn := &models.ProviderConnection{ID: "conn-anthropic"}
	connData := &shared.ConnectionData{APIKey: "sk-ant-api"}

	orig := anthropicCatalogURL
	anthropicCatalogURL = srv.URL
	defer func() { anthropicCatalogURL = orig }()

	got := h.fetchAnthropicLiveCatalog(context.Background(), conn, connData, "sk-ant-api")
	if gotBeta != "" {
		t.Errorf("anthropic-beta = %q, want empty on the api-key lane", gotBeta)
	}
	if gotKey != "sk-ant-api" {
		t.Errorf("x-api-key = %q, want sk-ant-api", gotKey)
	}
	if len(got) != 1 || got[0].ID != "claude-opus-5" {
		t.Errorf("models = %+v, want one entry", got)
	}
}
