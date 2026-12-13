package chat

import (
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// seedCustomGateway seeds one OpenAI-compatible provider node (prefix
// "kenari"), its connection, and one custom model row for it — the shape a
// custom catalog gateway has in production.
func seedCustomGateway(t *testing.T, database *sql.DB, prefix, modelID string) {
	t.Helper()
	nodeData := `{"prefix":"` + prefix + `","apiType":"openai-compatible","baseUrl":"https://kenari.example.com/v1/chat/completions"}`
	if _, err := database.Exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES
		(?, 'openai-compatible', 'Kenari', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		"openai-compatible-chat-"+prefix, nodeData); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', 'Kenari Conn', 1, 1, '{"apiKey":"sk-k"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		"conn-"+prefix, "openai-compatible-chat-"+prefix); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	value, _ := json.Marshal(map[string]any{"providerAlias": prefix, "id": modelID, "type": "llm", "name": modelID})
	if _, err := database.Exec(`INSERT INTO kv (scope, key, value) VALUES ('customModels', ?, ?)`,
		prefix+"|"+modelID+"|llm", string(value)); err != nil {
		t.Fatalf("seed custom model: %v", err)
	}
}

func derefOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func loadCatalogFixture(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model-catalog.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write catalog fixture: %v", err)
	}
	if err := providers.LoadCatalogFromFile(path); err != nil {
		t.Fatalf("load catalog fixture: %v", err)
	}
}

// A custom gateway's catalog entry is keyed by its public prefix, but the caps
// chain is addressed with the provider node's storage id — so the declared
// limits never reached /v1/models and the model published the substring table's
// floor (upstream decolua/9router#a0cf3dd6).
func TestHandleModels_CustomGatewayPublishesCatalogLimits(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}
	seedCustomGateway(t, database, "kenari", "glm-5-3-flash")
	loadCatalogFixture(t, `{"providers":{"kenari":{"glm-5-3-flash":{"contextWindow":1000000,"maxOutput":131072}}}}`)

	h := NewChatHandler(db.NewRepo(database))
	req := httptest.NewRequest(http.MethodGet, "/v1/models?connected=1", nil)
	rec := httptest.NewRecorder()
	h.HandleModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data []struct {
			ID                  string `json:"id"`
			ContextLength       *int   `json:"context_length"`
			MaxCompletionTokens *int   `json:"max_completion_tokens"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse models list: %v", err)
	}
	for _, entry := range resp.Data {
		if entry.ID != "kenari/glm-5-3-flash" {
			continue
		}
		if entry.ContextLength == nil || *entry.ContextLength != 1000000 {
			t.Errorf("context_length = %v, want the catalog's 1000000", derefOrZero(entry.ContextLength))
		}
		if entry.MaxCompletionTokens == nil || *entry.MaxCompletionTokens != 131072 {
			t.Errorf("max_completion_tokens = %v, want the catalog's 131072", derefOrZero(entry.MaxCompletionTokens))
		}
		return
	}
	t.Fatalf("kenari/glm-5-3-flash missing from /v1/models: %s", rec.Body.String())
}

// The single-model detail endpoint must publish the same numbers.
func TestHandleModelInfo_CustomGatewayPublishesCatalogLimits(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}
	seedCustomGateway(t, database, "kenari", "glm-5-3-flash")
	loadCatalogFixture(t, `{"providers":{"kenari":{"glm-5-3-flash":{"contextWindow":1000000,"maxOutput":131072}}}}`)

	h := NewChatHandler(db.NewRepo(database))
	req := httptest.NewRequest(http.MethodGet, "/v1/models/info?id=kenari/glm-5-3-flash", nil)
	rec := httptest.NewRecorder()
	h.HandleModelsInfo(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var info struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.ContextLength != 1000000 {
		t.Errorf("context_length = %d, want the catalog's 1000000: %s", info.ContextLength, rec.Body.String())
	}
	if info.MaxCompletionTokens != 131072 {
		t.Errorf("max_completion_tokens = %d, want the catalog's 131072: %s", info.MaxCompletionTokens, rec.Body.String())
	}
}

// A Codex image model must advertise the image lane, not chat completions,
// or discovery clients route it wrong (#2291). An LLM sibling on the same
// provider must keep the chat endpoint.
func TestHandleModelInfo_CodexImageModelAdvertisesImageEndpoint(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete connections: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	get := func(id string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/models/info?id="+id, nil)
		rec := httptest.NewRecorder()
		h.HandleModelsInfo(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("info %q: expected 200, got %d: %s", id, rec.Code, rec.Body.String())
		}
		var info map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Fatalf("info %q: parse: %v", id, err)
		}
		return info
	}

	if got := get("cx/gpt-image-2.6-flare")["endpoint"]; got != "/v1/images/generations" {
		t.Errorf("cx/gpt-image-2.6-flare endpoint = %v, want /v1/images/generations", got)
	}
	if got := get("cx/gpt-5.6-sol")["endpoint"]; got != "/v1/chat/completions" {
		t.Errorf("cx/gpt-5.6-sol endpoint = %v, want /v1/chat/completions", got)
	}
}
