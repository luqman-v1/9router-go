package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// Tag-based connection routing end to end (issue #2677). This file only
// names pre-existing symbols, so on a base tree it compiles and the first
// test fails behaviourally: the priority-0 untagged connection serves the
// tagged request because the base selection never reads metadata.tags.

func TestChatCompletionsRoutingTagsPickTaggedConnection(t *testing.T) {
	euUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"from-tagged","choices":[{"message":{"content":"eu"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer euUpstream.Close()
	plainUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"from-plain","choices":[{"message":{"content":"plain"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer plainUpstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	euData, _ := json.Marshal(map[string]any{
		"apiKey":               "key-eu",
		"baseUrl":              euUpstream.URL,
		"providerSpecificData": map[string]any{"tags": []string{"eu"}},
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-eu', 'deepseek', 'apikey', 'Tagged EU', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(euData)); err != nil {
		t.Fatalf("failed to insert tagged connection: %v", err)
	}
	plainData, _ := json.Marshal(map[string]any{"apiKey": "key-plain", "baseUrl": plainUpstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-plain', 'deepseek', 'apikey', 'Plain', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(plainData)); err != nil {
		t.Fatalf("failed to insert plain connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	reqBody := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":false,"metadata":{"tags":"eu"}}`
	req := httptest.NewRequest("POST", "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if resp.ID != "from-tagged" {
		t.Errorf("a metadata.tags request must be served by the tagged connection, got id %q", resp.ID)
	}
}

// A request without metadata keeps the default priority order: conn-plain
// (priority 0) serves, exactly as on a tree without this feature.
func TestChatCompletionsWithoutTagsKeepsDefaultOrder(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"from-plain","choices":[{"message":{"content":"plain"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	euData, _ := json.Marshal(map[string]any{
		"apiKey":               "key-eu",
		"baseUrl":              upstream.URL,
		"providerSpecificData": map[string]any{"tags": []string{"eu"}},
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-eu', 'deepseek', 'apikey', 'Tagged EU', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(euData)); err != nil {
		t.Fatalf("failed to insert tagged connection: %v", err)
	}
	plainData, _ := json.Marshal(map[string]any{"apiKey": "key-plain", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-plain', 'deepseek', 'apikey', 'Plain', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(plainData)); err != nil {
		t.Fatalf("failed to insert plain connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	reqBody := `{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest("POST", "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d, body: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}
	if resp.ID != "from-plain" {
		t.Errorf("an untagged request must keep the default order, got id %q", resp.ID)
	}
}
