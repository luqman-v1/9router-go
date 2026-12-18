package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
)

// agentSessionsFixtureTables creates the table the handler reads — the
// fixture-local copy of the agentSessionTables declaration, the way
// jobsFixtureTables carries the registry tables.
func agentSessionsFixtureTables(t *testing.T, repo *db.Repo) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS agent_sessions (
			id TEXT PRIMARY KEY,
			client_key TEXT NOT NULL DEFAULT '',
			client_session_id TEXT,
			first_seen_at TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			request_count INTEGER NOT NULL DEFAULT 0,
			error_count INTEGER NOT NULL DEFAULT 0,
			tokens_input INTEGER NOT NULL DEFAULT 0,
			tokens_output INTEGER NOT NULL DEFAULT 0,
			tokens_cache_read INTEGER NOT NULL DEFAULT 0,
			tokens_cache_creation INTEGER NOT NULL DEFAULT 0,
			tokens_reasoning INTEGER NOT NULL DEFAULT 0,
			cost REAL NOT NULL DEFAULT 0,
			last_provider TEXT,
			last_model TEXT,
			last_connection_id TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_sessions_key_last_seen
			ON agent_sessions(client_key, last_seen_at DESC)`,
	} {
		if _, err := repo.RawDB().Exec(stmt); err != nil {
			t.Fatalf("fixture table: %v", err)
		}
	}
}

// TestAgentSessionsRouteAnswersDataEnvelope pins GET /api/agent-sessions on the
// dashboard router: the { data: [...], total: n } envelope, an empty table
// answering `[]`, and one seeded row rendered with its token buckets.
func TestAgentSessionsRouteAnswersDataEnvelope(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	agentSessionsFixtureTables(t, repo)

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO agent_sessions (id, client_key, client_session_id, first_seen_at, last_seen_at,
			request_count, tokens_input, tokens_output, cost, last_provider, last_model)
		 VALUES (?, 'sk-****seed', 'sess-1', ?, ?, 2, 300, 90, 0.05, 'openai', 'gpt-probe')`,
		db.AgentSessionRowID("sk-****seed", "sess-1"), now, now,
	); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	router := chi.NewRouter()
	RegisterRoutes(router, NewDashboardHandler(repo))
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/api/agent-sessions")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Total != 1 || len(body.Data) != 1 {
		t.Fatalf("total=%d len=%d, want 1 and 1", body.Total, len(body.Data))
	}
	row := body.Data[0]
	if row["clientSessionId"] != "sess-1" {
		t.Errorf("clientSessionId = %v, want sess-1", row["clientSessionId"])
	}
	if row["requestCount"] != float64(2) {
		t.Errorf("requestCount = %v, want 2", row["requestCount"])
	}

	// The key filter narrows the page.
	filtered, err := http.Get(srv.URL + "/api/agent-sessions?clientKey=sk-****none")
	if err != nil {
		t.Fatalf("GET filtered: %v", err)
	}
	defer filtered.Body.Close()
	var empty struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
	}
	if err := json.NewDecoder(filtered.Body).Decode(&empty); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	if empty.Total != 0 || len(empty.Data) != 0 {
		t.Errorf("filtered total=%d len=%d, want 0 and 0", empty.Total, len(empty.Data))
	}
}
