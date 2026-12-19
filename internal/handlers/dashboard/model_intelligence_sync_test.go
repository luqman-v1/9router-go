package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/modelintel"
)

// The manual sync trigger (issue #2678), driven with the leaderboard fetch
// swapped for a fixture — no test dials api.wulong.dev. This file names the
// modelintel package, so on a pristine base tree it fails to compile; the
// behavioural red for the route itself lives in model_intelligence_test.go,
// which names no new symbol and fails there with a 404.

func TestIntelligenceSyncPostRunsAndStores(t *testing.T) {
	prev := modelintel.FetchLeaderboards
	modelintel.FetchLeaderboards = func(ctx context.Context) (modelintel.ArenaLeaderboardMap, error) {
		board := modelintel.ArenaLeaderboardData{}
		board.Models = []modelintel.ArenaModelEntry{
			{Rank: 1, Model: "openai/gpt-5.6", Vendor: "OpenAI", Score: 1400, CI: 4, Votes: 9000, License: "proprietary"},
		}
		return modelintel.ArenaLeaderboardMap{"text": board}, nil
	}
	t.Cleanup(func() { modelintel.FetchLeaderboards = prev })

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	intelFixtureTables(t, repo)

	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/intelligence/sync", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/intelligence/sync = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success    bool `json:"success"`
		ModelCount int  `json:"modelCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !body.Success || body.ModelCount != 4 {
		t.Fatalf("sync = %+v, want success with 4 rows (one model × the text categories)", body)
	}

	// The status endpoint now reports the stored rows and the last sync.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/intelligence/sync", nil))
	var status struct {
		LastSync   string `json:"lastSync"`
		ModelCount int64  `json:"modelCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("status unreadable: %v\n%s", err, rec.Body.String())
	}
	if status.LastSync == "" || status.ModelCount != 4 {
		t.Fatalf("status = %+v, want lastSync and modelCount 4", status)
	}

	// A dry run previews without writing: clear, then dry-run, then zero rows.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/intelligence/sync", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE sync = %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/intelligence/sync", strings.NewReader(`{"dryRun":true}`)))
	var dry struct {
		Success    bool `json:"success"`
		ModelCount int  `json:"modelCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dry); err != nil {
		t.Fatalf("dry body unreadable: %v\n%s", err, rec.Body.String())
	}
	if !dry.Success || dry.ModelCount != 4 {
		t.Fatalf("dry run = %+v, want success with the preview count", dry)
	}
	var n int
	if err := repo.RawDB().QueryRow(`SELECT COUNT(*) FROM model_intelligence`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("dry run wrote %d rows, want 0", n)
	}
}

func TestIntelligenceSyncPostFailureAnswers502(t *testing.T) {
	prev := modelintel.FetchLeaderboards
	modelintel.FetchLeaderboards = func(ctx context.Context) (modelintel.ArenaLeaderboardMap, error) {
		return nil, context.DeadlineExceeded
	}
	t.Cleanup(func() { modelintel.FetchLeaderboards = prev })

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	intelFixtureTables(t, repo)

	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/intelligence/sync", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("failed sync = %d, want 502 (OmniRoute's contract): %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body unreadable: %v\n%s", err, rec.Body.String())
	}
	if body.Success || body.Error == "" {
		t.Fatalf("failure body = %+v, want success:false with the error", body)
	}
}
