package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// TestHandleChatCompletionsOpenCodeACP drives a request through the whole
// gateway path — the model id, the provider resolution, the executor and the
// OpenCode CLI — with the real CLI installed. It skips without the CLI.
func TestHandleChatCompletionsOpenCodeACP(t *testing.T) {
	bin, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode CLI not installed")
	}
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	connData, _ := json.Marshal(map[string]any{
		"opencodePath": bin,
		"opencodeHome": t.TempDir(),
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-ocacp', 'opencode-acp', 'none', 'OpenCode CLI', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		string(connData)); err != nil {
		t.Fatalf("insert connection: %v", err)
	}

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	reqBody := `{"model":"ocacp/big-pickle","messages":[{"role":"user","content":"Reply with exactly: PONG"}],"stream":false}`
	req := httptest.NewRequest("POST", "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	handler.HandleChatCompletions(rec, req)

	// The CLI's free tier refuses the turn when its quota is spent, which is
	// a 429 the gateway must surface rather than an empty 200.
	if rec.Code != http.StatusOK && rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if rec.Code == http.StatusTooManyRequests {
		t.Skip("the OpenCode free tier refused the turn (quota spent)")
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v: %s", err, rec.Body.String())
	}
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("no choices: %s", rec.Body.String())
	}
	t.Logf("answer: %s", rec.Body.String())
}
