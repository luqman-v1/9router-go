package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
)

// The Codex backend lists an account's models at
// backend-api/codex/models?client_version=<cli> (upstream decolua/9router
// src/app/api/providers/[id]/models/route.js). Without the resolver a model
// released after the last gateway build is absent from /v1/models until a new
// release ships the static registry entry (#2255).

func TestParseCodexLiveModels(t *testing.T) {
	body := `{"models":[
		{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","context_window":272000,"max_context_window":872000,
		 "default_reasoning_level":"medium","input_modalities":["text","image"],
		 "supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]},
		{"slug":"gpt-reserve","display_name":"GPT-Reserve","context_window":272000,"max_context_window":272000,
		 "input_modalities":["text"]},
		{"slug":"gpt-6-luna"},
		{"slug":""}
	]}`
	got := parseCodexLiveModels([]byte(body))

	want := []string{"gpt-6-luna", "gpt-6-luna[1m]", "gpt-6-luna-review", "gpt-reserve", "gpt-reserve-review"}
	if ids := idsOf(got); !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}

	luna := got[0]
	if luna.ContextLength != 272000 {
		t.Errorf("gpt-6-luna context = %d, want 272000", luna.ContextLength)
	}
	if !luna.LimitsAuthoritative {
		t.Error("a feed-declared window must be authoritative")
	}
	if luna.Capabilities == nil {
		t.Fatal("gpt-6-luna capabilities = nil, want the feed block")
	}
	if !luna.Capabilities.Thinking || !luna.Capabilities.Vision || !luna.Capabilities.Agentic {
		t.Errorf("gpt-6-luna capabilities = %+v, want thinking+vision+agentic", *luna.Capabilities)
	}
	if !slices.Equal(luna.Capabilities.ThinkingLevels, []string{"low", "medium", "high"}) {
		t.Errorf("reasoning levels = %v, want the supported_reasoning_levels order", luna.Capabilities.ThinkingLevels)
	}
	if luna.Capabilities.ThinkingDefault != "medium" {
		t.Errorf("default level = %q, want medium", luna.Capabilities.ThinkingDefault)
	}

	// max_context_window > context_window publishes the [1m] variant with the
	// wider window; the equal case adds nothing.
	extended := got[1]
	if extended.ContextLength != 872000 {
		t.Errorf("gpt-6-luna[1m] context = %d, want 872000", extended.ContextLength)
	}
	if extended.Capabilities == nil || extended.Capabilities.ContextWindow != 872000 {
		t.Errorf("gpt-6-luna[1m] capabilities = %+v, want contextWindow 872000", extended.Capabilities)
	}
	for _, m := range got {
		if m.ID == "gpt-reserve[1m]" {
			t.Error("gpt-reserve got an [1m] variant although max_context_window equals context_window")
		}
	}
}

func TestParseCodexLiveModels_Invalid(t *testing.T) {
	for _, body := range []string{`not json`, `{}`, `{"models":[]}`} {
		if got := parseCodexLiveModels([]byte(body)); len(got) != 0 {
			t.Errorf("parseCodexLiveModels(%q) = %v, want none", body, got)
		}
	}
}

func TestFetchCodexLiveCatalog_RequestShape(t *testing.T) {
	resetLiveCatalog(t)

	var gotPath, gotQuery, gotAuth, gotOriginator, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("client_version")
		gotAuth = r.Header.Get("Authorization")
		gotOriginator = r.Header.Get("originator")
		gotVersion = r.Header.Get("version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-6.4-nova","context_window":300000}]}`))
	}))
	defer srv.Close()
	codexCatalogURL = srv.URL + "/backend-api/codex/models"

	h := &ChatHandler{Client: srv.Client()}
	conn := &models.ProviderConnection{ID: "conn-codex"}
	connData := &shared.ConnectionData{AccessToken: "codex-oauth-token"}

	got := h.fetchCodexLiveCatalog(context.Background(), conn, connData, connData.AccessToken)

	if gotPath != "/backend-api/codex/models" {
		t.Errorf("path = %q", gotPath)
	}
	if gotQuery == "" {
		t.Error("client_version query missing: the backend rejects a request without it")
	}
	if gotAuth != "Bearer codex-oauth-token" {
		t.Errorf("Authorization = %q, want the connection's bearer", gotAuth)
	}
	if gotOriginator != "codex_cli_rs" {
		t.Errorf("originator = %q, want codex_cli_rs", gotOriginator)
	}
	if gotVersion == "" {
		t.Error("version header missing: model discovery must identify as the CLI")
	}
	if len(got) != 2 || got[0].ID != "gpt-6.4-nova" || got[0].ContextLength != 300000 {
		t.Fatalf("models = %+v, want the feed entry with its window plus its review variant", got)
	}
}

func TestFetchCodexLiveCatalog_Non200(t *testing.T) {
	resetLiveCatalog(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	codexCatalogURL = srv.URL

	h := &ChatHandler{Client: srv.Client()}
	conn := &models.ProviderConnection{ID: "conn-codex"}
	connData := &shared.ConnectionData{AccessToken: "expired"}

	if got := h.fetchCodexLiveCatalog(context.Background(), conn, connData, connData.AccessToken); len(got) != 0 {
		t.Fatalf("models = %v, want nil so the caller keeps the static registry", got)
	}
}

// TestHandleModels_CodexLiveCatalogReplacesStatic proves the feed drives
// /v1/models for an active Codex connection: a model the static registry has
// never heard of is published, and static-only entries disappear.
func TestHandleModels_CodexLiveCatalogReplacesStatic(t *testing.T) {
	resetLiveCatalog(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[
			{"slug":"gpt-6.4-nova","display_name":"GPT-6.4 Nova","context_window":300000,"max_context_window":900000,
			 "supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}
		]}`))
	}))
	defer srv.Close()
	codexCatalogURL = srv.URL

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM kv WHERE scope='customModels'`); err != nil {
		t.Fatalf("delete customs: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-codex-live', 'codex', 'oauth', 'Codex Live', 1, 1, '{"accessToken":"codex-oauth-token"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed codex: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()
	// Fork divergence (cache-only /v1/models): discovery happens on the
	// dashboard refresh path (fetchAndStoreLiveCatalog), so populate the
	// cache before listing — same adaptation as live_catalog_commandcode_test.
	codexConnData := &shared.ConnectionData{AccessToken: "codex-oauth-token"}
	seedConn := &models.ProviderConnection{ID: "conn-codex-live", Provider: "codex", IsActive: 1}
	if discovered := h.fetchAndStoreLiveCatalog(context.Background(), seedConn, codexConnData, "codex"); len(discovered) == 0 {
		t.Fatalf("codex live catalog discovery produced nothing")
	}
	resp := fetchModels(t, h, "")

	windows := map[string]int{}
	for _, m := range resp.Data {
		windows[m.ID] = m.ContextLength
	}
	if got := windows["cx/gpt-6.4-nova"]; got != 300000 {
		t.Errorf("cx/gpt-6.4-nova context = %d, want the feed's 300000 (all ids: %v)", got, windows)
	}
	if got := windows["cx/gpt-6.4-nova[1m]"]; got != 900000 {
		t.Errorf("cx/gpt-6.4-nova[1m] context = %d, want max_context_window 900000", got)
	}
	if _, ok := windows["cx/gpt-6-astra"]; ok {
		t.Errorf("static registry entry leaked next to a live catalog: %v", windows)
	}
}

// An inactive Codex row must not be consulted, so the resolver is never called
// for it (the listing only visits active connections).
func TestHandleModels_CodexInactiveRowSkipsLiveCatalog(t *testing.T) {
	resetLiveCatalog(t)

	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-6.4-nova"}]}`))
	}))
	defer srv.Close()
	codexCatalogURL = srv.URL

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-codex-off', 'codex', 'oauth', 'Codex Off', 1, 0, '{"accessToken":"codex-oauth-token"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed codex: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()
	_ = fetchModels(t, h, "")

	if called {
		t.Error("the codex catalog was fetched for an inactive connection")
	}
}

// A pinned enabledModels list is the operator's decision; the live catalog
// must not replace it (same rule every resolver follows).
func TestHandleModels_CodexPinnedModelsSkipLiveCatalog(t *testing.T) {
	resetLiveCatalog(t)

	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-6.4-nova"}]}`))
	}))
	defer srv.Close()
	codexCatalogURL = srv.URL

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-codex-pinned', 'codex', 'oauth', 'Codex Pinned', 1, 1, '{"accessToken":"codex-oauth-token","providerSpecificData":{"enabledModels":["gpt-6-luna"]}}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed codex: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	h.Client = srv.Client()
	resp := fetchModels(t, h, "")

	if called {
		t.Error("the codex catalog was fetched despite a pinned enabledModels list")
	}
	var found bool
	for _, m := range resp.Data {
		if m.ID == "cx/gpt-6-luna" {
			found = true
		}
		if strings.Contains(m.ID, "gpt-6.4-nova") {
			t.Errorf("live model bypassed the pin: %q", m.ID)
		}
	}
	if !found {
		t.Error("pinned gpt-6-luna missing from the listing")
	}
}
