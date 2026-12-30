package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"

	"github.com/go-chi/chi/v5"
)

// TestSetupServerRouter_SkillsRoutesAreLive pins the skills endpoints to the
// router the server actually mounts (SetupServerRouter), not the tests-only
// dashboard.RegisterRoutes table — the trap that made the jailbreak excludes
// pair answer 404 on the live gateway while dashboard tests passed.
func TestSetupServerRouter_SkillsRoutesAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "skills-router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("skills-router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	for _, path := range []string{"/api/skills/search?q=skills", "/api/skills/featured"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Errorf("GET %s is not registered on the production router: %s", path, rec.Body.String())
		}
	}
}
