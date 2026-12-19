package chat

import (
	"database/sql"
	"testing"

	"9router/proxy/internal/db"
)

func resetRouteCheckFixture(t *testing.T, database *sql.DB) *db.Repo {
	t.Helper()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM providerNodes`); err != nil {
		t.Fatalf("clear providerNodes: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}
	return db.NewRepo(database)
}

func TestCheckModelRoute_DisconnectedProviderAndCustomPrefix(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := resetRouteCheckFixture(t, database)
	h := NewChatHandler(repo)

	if _, err := repo.CreateProviderNode("anthropic-compatible-deepseek", "anthropic-compatible", "DeepSeek Node",
		`{"prefix":"e2eds","apiType":"","baseUrl":"https://api.example.com"}`); err != nil {
		t.Fatalf("CreateProviderNode: %v", err)
	}

	cases := []struct {
		name         string
		model        string
		wantProvider string
		wantReason   string
	}{
		{"built-in provider without connection", "deepseek/deepseek-v4.1-flash-1214", "deepseek", ModelRouteNoActiveConnection},
		{"custom node prefix without connection", "e2eds/deepseek-v4.1-flash-1214", "e2eds", ModelRouteNoActiveConnection},
		{"unknown prefix", "unknown-prefix/foo", "unknown-prefix", ModelRouteUnresolved},
		{"empty id", "", "", ModelRouteUnresolved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := h.CheckModelRoute(t.Context(), tc.model)
			if got.Routable {
				t.Fatalf("expected not routable, got %+v", got)
			}
			if got.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (%+v)", got.Reason, tc.wantReason, got)
			}
			if got.Provider != tc.wantProvider {
				t.Fatalf("provider = %q, want %q (%+v)", got.Provider, tc.wantProvider, got)
			}
		})
	}
}

func TestCheckModelRoute_FollowsCustomNodeConnectionState(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := resetRouteCheckFixture(t, database)
	if _, err := repo.CreateProviderNode("anthropic-compatible-deepseek", "anthropic-compatible", "DeepSeek Node",
		`{"prefix":"e2eds","apiType":"","baseUrl":"https://api.example.com"}`); err != nil {
		t.Fatalf("CreateProviderNode: %v", err)
	}
	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-node", "anthropic-compatible-deepseek", "apikey", "DeepSeek Node", nil, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	h := NewChatHandler(repo)

	got := h.CheckModelRoute(t.Context(), "e2eds/deepseek-v4.1-flash-1214")
	if !got.Routable || got.Provider != "anthropic-compatible-deepseek" {
		t.Fatalf("connected node must be routable, got %+v", got)
	}
	if got := h.CheckModelRoute(t.Context(), "deepseek/deepseek-v4.1-flash-1214"); got.Routable || got.Reason != ModelRouteNoActiveConnection {
		t.Fatalf("built-in deepseek still has no connection, got %+v", got)
	}

	if _, err := database.Exec(`UPDATE providerConnections SET isActive = 0 WHERE id = 'conn-node'`); err != nil {
		t.Fatalf("disable connection: %v", err)
	}
	got = h.CheckModelRoute(t.Context(), "e2eds/deepseek-v4.1-flash-1214")
	if got.Routable || got.Reason != ModelRouteNoActiveConnection || got.Provider != "e2eds" {
		t.Fatalf("disabled node connection must report no active connection, got %+v", got)
	}
}

func TestCheckModelRoute_ComboRoutableWhenAnyMemberCanServe(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := resetRouteCheckFixture(t, database)
	if err := repo.CreateCombo("combo-mixed", "combo-mixed", "chat", `["deepseek/deepseek-chat","oc/big-pickle"]`, "fallback", ""); err != nil {
		t.Fatalf("CreateCombo mixed: %v", err)
	}
	if err := repo.CreateCombo("combo-dead", "combo-dead", "chat", `["deepseek/deepseek-chat"]`, "fallback", ""); err != nil {
		t.Fatalf("CreateCombo dead: %v", err)
	}
	h := NewChatHandler(repo)

	got := h.CheckModelRoute(t.Context(), "combo-mixed")
	if !got.Routable || got.Provider != "opencode" {
		t.Fatalf("combo with a no-auth member must be routable, got %+v", got)
	}
	got = h.CheckModelRoute(t.Context(), "combo-dead")
	if got.Routable || got.Reason != ModelRouteNoActiveConnection || got.Provider != "deepseek" {
		t.Fatalf("combo whose members are all disconnected must not be routable, got %+v", got)
	}
}

func TestCheckModelRoute_ActiveConnectionAndAlias(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := resetRouteCheckFixture(t, database)
	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-ds", "deepseek", "apikey", "DeepSeek", nil, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	h := NewChatHandler(repo)

	for _, model := range []string{"ds/deepseek-reasoner", "deepseek/deepseek-reasoner"} {
		got := h.CheckModelRoute(t.Context(), model)
		if !got.Routable || got.Provider != "deepseek" {
			t.Fatalf("%s must be routable through the active deepseek connection, got %+v", model, got)
		}
	}
}
