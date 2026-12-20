package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"

	"github.com/go-chi/chi/v5"
)

// TestSetupServerRouter_DashboardUsageSurfaceServesSessions pins the dashboard
// usage surface to the RequireDashboardAuth group only (issue #2831).
//
// SetupRoutes (mounted behind RequireApiKey) carried duplicate registrations of
// the whole usage surface. The route-table probe on origin/main shows chi
// dispatches those paths to the dashboard group's copies already — the engine
// group's registrations are shadowed — so the deletion is dead-code removal,
// and the one live gap is /debug/traces: it was registered ONLY in the engine
// group, so a dashboard session got 401 from RequireApiKey (the same wiring bug
// the AutoClaw check-in routes had, pinned by
// TestSetupServerRouter_AutoClawCheckinRoutesAreLive).
//
// The SSE stream endpoints are excluded from the credential loops: the handler
// holds the connection open, so a recorder-based request never returns. They
// are asserted with an anonymous request instead — a 401 from the gate (not a
// chi "page not found") proves the route is registered and gated without
// entering the streaming handler.
func TestSetupServerRouter_DashboardUsageSurfaceServesSessions(t *testing.T) {
	t.Setenv("JWT_SECRET", "usage-surface-router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	if _, err := database.Exec(`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt)
		VALUES ('usage-surface-1', 'engine-key-fixture', 'Engine Key Fixture', 'mac-1', 1, '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed engine key: %v", err)
	}

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("usage-surface-router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	serve := func(method, path, credential string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		switch credential {
		case "session":
			req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		case "engine-key":
			req.Header.Set("Authorization", "Bearer engine-key-fixture")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Every path of the surface must answer a dashboard session through the
	// RequireDashboardAuth group. chi's own "404 page not found" means the
	// route is not registered at all; a 401 means the wrong gate served it.
	sessionPaths := []struct{ method, path string }{
		{"GET", "/usage/stats"},
		{"GET", "/api/usage/stats"},
		{"GET", "/usage/chart"},
		{"GET", "/api/usage/chart"},
		{"GET", "/api/usage/dashboard"},
		{"GET", "/api/usage/request-details"},
		{"GET", "/api/usage/export"},
		{"GET", "/api/usage/request-details/999"},
		{"GET", "/api/minimax/checkins"},
		{"POST", "/api/minimax/checkins/conn-x"},
		{"GET", "/api/usage/providers"},
		{"GET", "/api/usage/api-keys"},
		{"GET", "/api/usage/autoclaw-credits"},
		{"GET", "/api/usage/conn-x"},
		{"GET", "/api/usage/conn-x/reset-credits"},
		{"POST", "/api/usage/conn-x/reset-credits/consume"},
		{"GET", "/api/usage/conn-x/glm-reset-cards"},
		{"POST", "/api/usage/conn-x/glm-reset-cards"},
		{"GET", "/api/usage/conn-x/claude-reset-credits"},
		{"POST", "/api/usage/conn-x/claude-reset-credits/consume"},
		{"GET", "/debug/traces"},
	}
	for _, p := range sessionPaths {
		rec := serve(p.method, p.path, "session")
		if rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "page not found") {
			t.Errorf("%s %s is not registered on the production router", p.method, p.path)
			continue
		}
		if rec.Code == http.StatusUnauthorized {
			t.Errorf("%s %s answers 401 to a dashboard session (status %d): %s", p.method, p.path, rec.Code, firstLine(rec.Body.String()))
		}
	}

	// The stream endpoints: a 401 from the dashboard gate proves the route is
	// registered and gated; a chi 404 would mean the registration is gone.
	for _, p := range []struct{ method, path string }{
		{"GET", "/usage/stream"},
		{"GET", "/api/usage/stream"},
	} {
		rec := serve(p.method, p.path, "")
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Unauthorized") {
			t.Errorf("%s %s anonymous = %d %s, want 401 from the dashboard gate", p.method, p.path, rec.Code, firstLine(rec.Body.String()))
		}
	}

	// A valid engine key must never be served by the engine group's
	// RequireApiKey copy: that gate's 401 message ("Authentication required.
	// Provide an API key via ...") is the fingerprint of the deleted
	// registrations. The dashboard gate admits active client API keys by
	// design (upstream dashboardGuard parity, so CLI tools keep working), so
	// a 200 here is the expected shape — the assertion pins WHERE the answer
	// comes from, not that keys are refused.
	for _, p := range sessionPaths {
		if p.method == "POST" {
			continue
		}
		rec := serve(p.method, p.path, "engine-key")
		if rec.Code == http.StatusUnauthorized && strings.Contains(rec.Body.String(), "Authentication required") {
			t.Errorf("%s %s was served by the engine group's RequireApiKey (status %d): %s", p.method, p.path, rec.Code, firstLine(rec.Body.String()))
		}
	}
}

// firstLine returns the first line of a response body, trimmed for messages.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	if len(s) > 90 {
		return s[:90]
	}
	return s
}
