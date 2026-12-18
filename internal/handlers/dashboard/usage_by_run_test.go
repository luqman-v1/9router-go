package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// seedRunTaggedUsage writes one usageHistory row tagged with runTag, the way
// the chat usage bundle persists the client's x-omniroute-session-id (#2712).
func seedRunTaggedUsage(t *testing.T, repo *db.Repo, runTag, model string, prompt, completion int, cost float64) {
	t.Helper()
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta, sessionTag)
		 VALUES (?, 'openai', ?, 'conn-1', 'sk-****wxyz', '/v1/chat/completions', ?, ?, ?, 'success', '{}', '{}', ?)`,
		time.Now().UTC().Format(time.RFC3339), model, prompt, completion, cost, runTag,
	); err != nil {
		t.Fatalf("seed tagged usage row: %v", err)
	}
}

// TestUsageByRunEndpointServesTaggedCostRows drives the full dashboard route
// table, so it also pins the registration order: /api/usage/by-run is a static
// segment that must answer before /api/usage/{connectionId} can swallow it.
func TestUsageByRunEndpointServesTaggedCostRows(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	// The test database carries a hand-written schema; the usage ledger is
	// part of the core schema the app applies on boot.
	if err := db.EnsureCoreSchema(repo.RawDB()); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	seedRunTaggedUsage(t, repo, "lane-1/run-42", "gpt-first", 100, 50, 0.021)
	seedRunTaggedUsage(t, repo, "lane-1/run-42", "gpt-second", 10, 5, 0.002)
	seedRunTaggedUsage(t, repo, "lane-1/run-43", "gpt-other", 1, 1, 0.0001)

	router := setupTestRouter(repo)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/by-run?run_id=lane-1/run-42", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("unmarshal rows: %v (body: %s)", err, rec.Body.String())
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want exactly the two calls tagged lane-1/run-42", len(rows))
	}
	// Newest first: the later insert answers first.
	if rows[0]["model"] != "gpt-second" || rows[1]["model"] != "gpt-first" {
		t.Errorf("order = [%v, %v], want [gpt-second, gpt-first]", rows[0]["model"], rows[1]["model"])
	}
	for _, field := range []string{"provider", "model", "tokens_input", "tokens_output",
		"tokens_cache_read", "tokens_cache_creation", "tokens_reasoning", "amount_usd", "request_id", "timestamp"} {
		if _, ok := rows[0][field]; !ok {
			t.Errorf("response row missing contract field %q: %v", field, rows[0])
		}
	}
	if rows[0]["tokens_input"] != float64(10) || rows[0]["amount_usd"] != 0.002 {
		t.Errorf("row values = %v, want tokens_input 10 amount_usd 0.002", rows[0])
	}

	// Exact match only: the sibling run's row never joins another run's page.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/by-run?run_id=lane-1/run-43", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("sibling run status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("unmarshal sibling rows: %v", err)
	}
	if len(rows) != 1 || rows[0]["model"] != "gpt-other" {
		t.Errorf("sibling run rows = %v, want exactly gpt-other", rows)
	}
}

// TestUsageByRunEndpointValidatesRunID pins the query contract: run_id is
// required and at most 256 characters, anything else is a 400.
func TestUsageByRunEndpointValidatesRunID(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := db.EnsureCoreSchema(repo.RawDB()); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	router := setupTestRouter(repo)

	for _, tc := range []struct {
		name   string
		runID  string
		status int
	}{
		{"missing run_id", "", http.StatusBadRequest},
		{"over-length run_id", strings.Repeat("r", 257), http.StatusBadRequest},
		{"max-length run_id accepted", strings.Repeat("r", 256), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			url := "/api/usage/by-run"
			if tc.runID != "" {
				url += "?run_id=" + tc.runID
			}
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}
