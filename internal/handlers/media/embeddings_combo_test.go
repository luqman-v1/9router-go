package media

import (
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

func setupComboEmbeddingsDB(t *testing.T) (*sql.DB, func()) {
	t.Helper()
	database, cleanup := setupEmbeddingsTestDB(t)
	stmts := []string{
		// comboColumns in internal/db reads customPrompt; without it the combo
		// lookup fails and the request falls through to plain model resolution.
		`CREATE TABLE combos (
			id TEXT PRIMARY KEY,
			name TEXT UNIQUE NOT NULL,
			kind TEXT,
			models TEXT NOT NULL,
			customPrompt TEXT,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`,
		`CREATE TABLE providerNodes (
			id TEXT PRIMARY KEY,
			type TEXT,
			name TEXT,
			data TEXT NOT NULL,
			createdAt TEXT NOT NULL,
			updatedAt TEXT NOT NULL
		)`,
		// IF NOT EXISTS: setupEmbeddingsTestDB already creates settings.
		`CREATE TABLE IF NOT EXISTS settings (
			id INTEGER PRIMARY KEY,
			data TEXT NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := database.Exec(stmt); err != nil {
			cleanup()
			t.Fatalf("failed to create combo test table: %v", err)
		}
	}
	return database, cleanup
}

func seedEmbeddingsConnection(t *testing.T, database *sql.DB, id, provider, baseURL string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"apiKey": "sk-test", "baseUrl": baseURL})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', ?, 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, provider, provider+" test", string(data)); err != nil {
		t.Fatalf("seed provider connection %s: %v", id, err)
	}
}

// A combo used to resolve to its first seat only, so an upstream 429 failed the
// whole request even though the next seat was healthy.
func TestHandleEmbeddings_ComboFallsOverToNextSeat(t *testing.T) {
	database, cleanup := setupComboEmbeddingsDB(t)
	defer cleanup()

	var badHits, goodHits int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&badHits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","code":429}}`))
	}))
	defer bad.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&goodHits, 1)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("failed to parse upstream body: %v", err)
		}
		if got, _ := req["model"].(string); got != "text-embedding-ada-002" {
			t.Errorf("expected seat model text-embedding-ada-002, got %v", req["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2,0.3]}]}`))
	}))
	defer good.Close()

	seedEmbeddingsConnection(t, database, "conn-bad", "openrouter", bad.URL)
	seedEmbeddingsConnection(t, database, "conn-good", "openai", good.URL)

	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt) VALUES
		('combo-1', 'embcombo', 'llm', '["openrouter/openai/text-embedding-3-small","openai/text-embedding-ada-002"]', '', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	handler := newTestMediaHandler(db.NewRepo(database))
	req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"embcombo"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleEmbeddings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after failing over, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(&badHits); got != 1 {
		t.Errorf("expected the first seat to be tried once, got %d", got)
	}
	if got := atomic.LoadInt32(&goodHits); got != 1 {
		t.Errorf("expected the second seat to serve once, got %d", got)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if resp["object"] != "list" {
		t.Errorf("expected the second seat's body to reach the client, got %v", resp)
	}
}
