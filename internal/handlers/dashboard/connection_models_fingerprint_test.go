package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"

	"github.com/go-chi/chi/v5"
)

// The Antigravity model picker reads a live per-account catalog, and Google
// answers that fetch with 403 unless the request carries the client
// fingerprint every other Antigravity lane on this fork already sends
// (upstream decolua/9router@c779db2b).
func TestHandleGetConnectionModels_AntigravityCarriesClientFingerprint(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	connID := "conn-agy-fingerprint"
	if err := repo.CreateProviderConnectionFull(t.Context(), connID, "antigravity", "oauth", "Antigravity", nil,
		`{"accessToken": "***"}`); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	calls := withProbeStub(t, func(_ int, _ capturedProbe) (int, []byte, error) {
		return http.StatusOK, []byte(`{"models":{"gemini-4-carbon":{"displayName":"Gemini 4 Carbon"}}}`), nil
	})

	r := chi.NewRouter()
	r.Get("/api/providers/{id}/models", NewDashboardHandler(repo).HandleGetConnectionModels)
	req := httptest.NewRequest(http.MethodGet, "/api/providers/"+connID+"/models", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(*calls) != 1 {
		t.Fatalf("expected 1 probe, got %d", len(*calls))
	}
	p := (*calls)[0]
	if p.method != http.MethodPost {
		t.Errorf("method = %q, want POST", p.method)
	}
	wantURL := "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels"
	if p.url != wantURL {
		t.Errorf("url = %q, want %q", p.url, wantURL)
	}
	if got := p.headers.Get("X-Client-Name"); got != "antigravity" {
		t.Errorf("X-Client-Name = %q, want antigravity", got)
	}
	if got := p.headers.Get("X-Client-Version"); got != providers.AntigravityCLIVersion {
		t.Errorf("X-Client-Version = %q, want %q", got, providers.AntigravityCLIVersion)
	}
}
