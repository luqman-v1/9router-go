package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/resilience"
	"github.com/go-chi/chi/v5"
)

// Issue #2709: GET /api/routing/decisions/{requestId} explains one recorded
// request from the factors the dispatch path stored with its detail row —
// never recomputed from live state.

func seedRouteExplainTable(t *testing.T, repo *db.Repo) {
	t.Helper()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS usageHistory (
		timestamp TEXT, provider TEXT, model TEXT, connectionId TEXT, apiKey TEXT,
		clientKey TEXT, endpoint TEXT, promptTokens INTEGER, completionTokens INTEGER,
		cost REAL, status TEXT, tokens TEXT, meta TEXT
	);`); err != nil {
		t.Fatalf("create usageHistory: %v", err)
	}
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS requestDetails (
		id TEXT PRIMARY KEY, timestamp TEXT, provider TEXT, model TEXT,
		connectionId TEXT, status TEXT, data TEXT
	);`); err != nil {
		t.Fatalf("create requestDetails: %v", err)
	}
	// The hand-rolled tables above mirror the historical shape; the shared
	// write path may carry additive Go-only columns (usageHistory.tags from
	// #2741). Apply the additive set so the fixture never lags the writer.
	if err := db.EnsureAdditiveColumns(repo.RawDB()); err != nil {
		t.Fatalf("apply additive columns: %v", err)
	}
}

func seedRouteExplainRow(t *testing.T, repo *db.Repo, id string, data []byte) {
	t.Helper()
	seedRouteExplainTable(t, repo)
	if err := repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "openai", Model: "gpt-5", Status: "success",
		DetailID: id, DetailData: data,
	}); err != nil {
		t.Fatalf("seed detail row: %v", err)
	}
}

func routeExplainRouter(t *testing.T, repo *db.Repo) (*DashboardHandler, *chi.Mux) {
	t.Helper()
	dashH := NewDashboardHandler(repo)
	r := chi.NewRouter()
	RegisterRoutes(r, dashH)
	return dashH, r
}

const routeExplainComboRow = `{"id":"1750000000-gpt-5","provider":"openai","model":"gpt-5",` +
	`"requestedModel":"gpt-5","connectionId":"conn-1","account":"ops@example.com","combo":"fast",` +
	`"cacheSource":"","status":"success","timestamp":"2026-12-18T00:00:00.000Z",` +
	`"latency":{"ttft":120,"total":1234},"tokens":{"prompt_tokens":10,"completion_tokens":5},` +
	`"attempts":[{"connectionId":"conn-9","provider":"other","model":"m1","statusCode":429,"error":"rate limited","latencyMs":90}],` +
	`"routeDecision":[{"name":"Combo routing","value":"fast · strategy=cascade · candidates=2","status":"positive","weight":0.25,"contribution":0.25}]}`

func TestHandleRouteDecisionReturnsRecordedFactors(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedRouteExplainRow(t, repo, "1750000000-gpt-5", []byte(routeExplainComboRow))
	_, router := routeExplainRouter(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/api/routing/decisions/1750000000-gpt-5", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		RequestID      string         `json:"requestId"`
		RouteType      string         `json:"routeType"`
		Summary        string         `json:"summary"`
		Model          string         `json:"model"`
		RequestedModel string         `json:"requestedModel"`
		Provider       string         `json:"provider"`
		ConnectionID   string         `json:"connectionId"`
		Status         string         `json:"status"`
		DurationMs     int64          `json:"durationMs"`
		Tokens         map[string]any `json:"tokens"`
		Combo          string         `json:"combo"`
		Factors        []struct {
			Name         string  `json:"name"`
			Value        string  `json:"value"`
			Status       string  `json:"status"`
			Weight       float64 `json:"weight"`
			Contribution float64 `json:"contribution"`
		} `json:"factors"`
		Fallbacks []struct {
			Provider   string `json:"provider"`
			StatusCode int    `json:"statusCode"`
		} `json:"fallbacksTriggered"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if resp.RequestID != "1750000000-gpt-5" || resp.RouteType != "combo" {
		t.Errorf("requestId/routeType = %q/%q, want the id and combo", resp.RequestID, resp.RouteType)
	}
	for _, sub := range []string{"fast", "openai/gpt-5"} {
		if !strings.Contains(resp.Summary, sub) {
			t.Errorf("summary %q missing %q", resp.Summary, sub)
		}
	}
	if resp.Model != "gpt-5" || resp.RequestedModel != "gpt-5" || resp.Provider != "openai" ||
		resp.ConnectionID != "conn-1" || resp.Status != "success" || resp.DurationMs != 1234 ||
		resp.Combo != "fast" {
		t.Errorf("request summary incomplete: %+v", resp)
	}
	if resp.Tokens["prompt_tokens"] != float64(10) {
		t.Errorf("tokens = %v, want prompt_tokens 10", resp.Tokens)
	}

	// The recorded factors come back verbatim — the no-drift contract.
	if len(resp.Factors) != 1 {
		t.Fatalf("factors = %+v, want the one recorded factor", resp.Factors)
	}
	f := resp.Factors[0]
	if f.Name != "Combo routing" || f.Value != "fast · strategy=cascade · candidates=2" ||
		f.Status != "positive" || f.Weight != 0.25 || f.Contribution != 0.25 {
		t.Errorf("recorded factor drifted: %+v", f)
	}

	if len(resp.Fallbacks) != 1 || resp.Fallbacks[0].Provider != "other" || resp.Fallbacks[0].StatusCode != 429 {
		t.Errorf("fallbacksTriggered = %+v, want the 429 attempt", resp.Fallbacks)
	}
}

func TestHandleRouteDecisionUnknownIDIs404(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedRouteExplainTable(t, repo)
	_, router := routeExplainRouter(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/api/routing/decisions/never-recorded", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if !contains(rec.Body.String(), "Routing decision not found") {
		t.Errorf("body = %s, want the not-found message", rec.Body.String())
	}
}

func TestHandleRouteDecisionLegacyRowDerivesFactors(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedRouteExplainRow(t, repo, "1750000001-direct", []byte(
		`{"id":"1750000001-direct","provider":"openai","model":"gpt-5","requestedModel":"gpt-5",`+
			`"connectionId":"conn-1","status":"success","latency":{"ttft":10,"total":800},`+
			`"tokens":{"prompt_tokens":7,"completion_tokens":3},"cacheSource":"semantic"}`))
	_, router := routeExplainRouter(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/api/routing/decisions/1750000001-direct", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		RouteType string `json:"routeType"`
		Factors   []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"factors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.RouteType != "direct" {
		t.Errorf("routeType = %q, want direct", resp.RouteType)
	}
	want := map[string]string{
		"Direct routing":  "neutral",
		"Provider target": "positive",
		"Request outcome": "positive",
		"Latency":         "positive",
		"Cache":           "positive",
	}
	if len(resp.Factors) != len(want) {
		t.Fatalf("factors = %+v, want %v", resp.Factors, want)
	}
	for _, f := range resp.Factors {
		status, ok := want[f.Name]
		if !ok {
			t.Errorf("unexpected factor %q", f.Name)
			continue
		}
		if f.Status != status {
			t.Errorf("factor %q status = %q, want %q", f.Name, f.Status, status)
		}
	}
}

func TestHandleRouteDecisionResilienceSection(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedRouteExplainRow(t, repo, "1750000000-gpt-5", []byte(routeExplainComboRow))
	dashH, router := routeExplainRouter(t, repo)

	resilience.ResetAllBreakers()
	resilience.ResetSemaphores()
	t.Cleanup(func() {
		resilience.ResetAllBreakers()
		resilience.ResetSemaphores()
	})

	dashH.Resilience = resilience.DefaultController()
	resilience.BreakerFor("openai", resilience.BreakerOptions{}).RecordFailure()
	dashH.Resilience.BlockAccount("openai", "acct-1", "", time.Minute)

	req := httptest.NewRequest(http.MethodGet, "/api/routing/decisions/1750000000-gpt-5", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Resilience *struct {
			Breakers []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"breakers"`
			AccountGates []struct {
				Key          string `json:"key"`
				BlockedUntil string `json:"blockedUntil,omitempty"`
			} `json:"accountGates"`
		} `json:"resilience"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Resilience == nil {
		t.Fatalf("resilience section missing, body = %s", rec.Body.String())
	}
	foundBreaker, foundGate := false, false
	for _, b := range resp.Resilience.Breakers {
		if b.Name == "openai" {
			foundBreaker = true
		}
	}
	for _, g := range resp.Resilience.AccountGates {
		if strings.Contains(g.Key, "openai") && g.BlockedUntil != "" {
			foundGate = true
		}
	}
	if !foundBreaker || !foundGate {
		t.Errorf("resilience section incomplete: breakers found=%v, cooldown gate found=%v (%+v)",
			foundBreaker, foundGate, resp.Resilience)
	}
}
