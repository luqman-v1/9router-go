package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// mostKeysResponse decodes the /api/usage/providers payload: the providers
// list must stay exactly as it was, with the aggregate riding beside it.
type mostKeysResponse struct {
	Providers []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"providers"`
	MostKeys *struct {
		Provider   string `json:"provider"`
		ActiveKeys int    `json:"activeKeys"`
	} `json:"mostKeysProvider"`
}

func seedUsageProviderConn(t *testing.T, repo *db.Repo, id, provider string) {
	t.Helper()
	if err := repo.CreateProviderConnection(context.Background(), id, provider, "apikey", id, "sk-"+id); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

func getUsageProviders(t *testing.T, h *DashboardHandler) mostKeysResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/usage/providers", nil)
	h.HandleGetUsageProviders(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp mostKeysResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

func TestHandleGetUsageProvidersNamesProviderWithMostActiveKeys(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	seedUsageProviderConn(t, repo, "c-openai-1", "openai")
	seedUsageProviderConn(t, repo, "c-openai-2", "openai")
	seedUsageProviderConn(t, repo, "c-openai-3", "openai")
	seedUsageProviderConn(t, repo, "c-claude-1", "claude")
	seedUsageProviderConn(t, repo, "c-claude-2", "claude")
	// An inactive key must not count toward its provider's total.
	if err := repo.SetConnectionStatus("c-claude-2", false); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	resp := getUsageProviders(t, h)

	if len(resp.Providers) != 2 {
		t.Fatalf("providers list changed shape: got %d entries, want 2", len(resp.Providers))
	}
	if resp.MostKeys == nil {
		t.Fatal("response carries no mostKeysProvider aggregate")
	}
	if resp.MostKeys.Provider != "openai" {
		t.Errorf("mostKeysProvider.provider = %q, want openai", resp.MostKeys.Provider)
	}
	if resp.MostKeys.ActiveKeys != 3 {
		t.Errorf("mostKeysProvider.activeKeys = %d, want 3 (inactive key excluded)", resp.MostKeys.ActiveKeys)
	}
}

func TestHandleGetUsageProvidersMostKeysOmittedWithoutActiveKeys(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	seedUsageProviderConn(t, repo, "c-openai-1", "openai")
	if err := repo.SetConnectionStatus("c-openai-1", false); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	resp := getUsageProviders(t, h)

	if len(resp.Providers) != 1 {
		t.Fatalf("providers list changed shape: got %d entries, want 1", len(resp.Providers))
	}
	if resp.MostKeys != nil {
		t.Errorf("no active keys must omit the aggregate, got %+v", resp.MostKeys)
	}
}

func TestHandleGetUsageProvidersMostKeysTieBreaksFirstListed(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	seedUsageProviderConn(t, repo, "c-openai-1", "openai")
	seedUsageProviderConn(t, repo, "c-claude-1", "claude")

	resp := getUsageProviders(t, h)

	if resp.MostKeys == nil {
		t.Fatal("response carries no mostKeysProvider aggregate")
	}
	if resp.MostKeys.Provider != resp.Providers[0].ID {
		t.Errorf("tie must go to the first listed provider, got %q, list starts %q",
			resp.MostKeys.Provider, resp.Providers[0].ID)
	}
	if resp.MostKeys.ActiveKeys != 1 {
		t.Errorf("mostKeysProvider.activeKeys = %d, want 1", resp.MostKeys.ActiveKeys)
	}
}

func TestHandleGetUsageProvidersMostKeysIgnoresHiddenProvider(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	seedUsageProviderConn(t, repo, "c-mimo-1", "mimo-free")
	seedUsageProviderConn(t, repo, "c-mimo-2", "mimo-free")
	seedUsageProviderConn(t, repo, "c-openai-1", "openai")

	resp := getUsageProviders(t, h)

	if resp.MostKeys == nil {
		t.Fatal("response carries no mostKeysProvider aggregate")
	}
	if resp.MostKeys.Provider != "openai" {
		t.Errorf("a hidden provider must never win the aggregate, got %q", resp.MostKeys.Provider)
	}
	if resp.MostKeys.ActiveKeys != 1 {
		t.Errorf("mostKeysProvider.activeKeys = %d, want 1", resp.MostKeys.ActiveKeys)
	}
}
