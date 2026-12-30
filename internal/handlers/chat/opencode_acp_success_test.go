package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// TestHandleChatCompletionsOpenCodeACPSuccess drives a request through the
// whole gateway path against a mock upstream the CLI is pointed at.
//
// The OpenCode CLI reads its providers from its configuration, so the mock
// upstream is registered there. That makes the test independent of the free
// tier's quota, which the shared free account spends.
func TestHandleChatCompletionsOpenCodeACPSuccess(t *testing.T) {
	bin, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode CLI not installed")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"mock\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"PONG\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"mock\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	home := t.TempDir()
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			"mock": map[string]any{
				"npm":     "@ai-sdk/openai-compatible",
				"name":    "Mock",
				"options": map[string]any{"baseURL": upstream.URL + "/v1", "apiKey": "sk-test"},
				"models":  map[string]any{"mock-model": map[string]any{"name": "Mock Model"}},
			},
		},
	}
	raw, _ := json.Marshal(cfg)
	cfgDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	// The connection's own settings live under providerSpecificData, which is
	// what the executor's ConnData carries.
	connData, _ := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			"opencodePath": bin,
			"opencodeHome": home,
		},
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ocacp', 'opencode-acp', 'none', 'OpenCode CLI', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(connData)); err != nil {
		t.Fatalf("insert connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	reqBody := `{"model":"ocacp/mock-model","messages":[{"role":"user","content":"Reply with exactly: PONG"}],"stream":false}`
	req := httptest.NewRequest("POST", "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "PONG") {
		t.Fatalf("the answer did not reach the client: %s", rec.Body.String())
	}
	t.Logf("answer: %s", rec.Body.String())
}
