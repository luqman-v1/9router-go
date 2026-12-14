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

// TestSetupServerRouter_AutoClawCheckinRoutesAreLive pins the AutoClaw check-in
// endpoints to the router the server actually mounts (SetupServerRouter).
// They were registered only in SetupRoutes, which the server mounts behind
// RequireApiKey, so the dashboard's own session got 401 on every Claim click
// and GET /api/autoclaw/checkins 404'd on a production boot. The MiniMax
// sibling in SetupDashboardRoutes is the correct shape.
func TestSetupServerRouter_AutoClawCheckinRoutesAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "autoclaw-router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("autoclaw-router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	for _, path := range []string{"/api/autoclaw/checkins", "/api/autoclaw/checkins/autoclaw-missing"} {
		method := http.MethodGet
		if path != "/api/autoclaw/checkins" {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		// chi's own "404 page not found" means the route is not registered;
		// a JSON 404 from the handler ("connection not found") means it was
		// reached. 401 here is the wrong middleware (RequireApiKey instead of
		// the dashboard session gate), which the live gateway answered to the
		// dashboard's own cookie.
		unregistered := rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "page not found")
		if unregistered || rec.Code == http.StatusUnauthorized {
			t.Errorf("%s %s is not served to a dashboard session on the production router (status %d): %s", method, path, rec.Code, rec.Body.String())
		}
	}
}
