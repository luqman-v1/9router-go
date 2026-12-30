package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"

	"github.com/go-chi/chi/v5"
)

// TestSetupDashboardRoutes_SpamRankingIsLive pins GET /api/spam-ranking to the
// router the server actually mounts (SetupDashboardRoutes, under
// RequireDashboardAuth). The route lives in the real mount because the
// blacklist handlers beside it taught this repo that a route added only to the
// tests-only table 404s on a production boot.
func TestSetupDashboardRoutes_SpamRankingIsLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "spam-ranking-router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	if err := db.EnsureCoreSchema(database); err != nil {
		t.Fatalf("core schema: %v", err)
	}
	repo := db.NewRepo(database)
	// One capture row, so the payload is asserted with data behind it.
	if err := repo.InsertSpamRequest(db.SpamRequestInsert{
		Ts:         time.Now().UTC().UnixMicro(),
		ClientIP:   "203.0.113.10",
		Country:    "US",
		MaskedKey:  "sk-abc…1234",
		Status:     "success",
		StatusCode: 200,
	}); err != nil {
		t.Fatalf("seed capture row: %v", err)
	}

	r := chi.NewRouter()
	SetupDashboardRoutes(r, repo, nil)

	token, err := auth.Sign("spam-ranking-router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/spam-ranking?period=7d&limit=50", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/spam-ranking on the production dashboard mount got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Period string `json:"period"`
		ByIP   []struct {
			IP       string `json:"ip"`
			Requests int64  `json:"requests"`
		} `json:"byIp"`
		Recent []struct {
			ClientIP string `json:"clientIp"`
			APIKey   string `json:"apiKeyMasked"`
		} `json:"recent"`
		Blocked []json.RawMessage `json:"blocked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Period != "7d" || len(body.ByIP) != 1 || body.ByIP[0].IP != "203.0.113.10" {
		t.Errorf("ranking payload wrong: %+v", body.ByIP)
	}
	if len(body.Recent) != 1 || body.Recent[0].ClientIP != "203.0.113.10" {
		t.Errorf("recent payload wrong: %+v", body.Recent)
	}
	if body.Recent[0].APIKey == "" {
		t.Errorf("recent row lost its masked key")
	}
	if body.Blocked == nil {
		t.Errorf("blocked list missing from the payload")
	}
}
