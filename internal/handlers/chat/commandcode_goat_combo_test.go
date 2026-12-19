package chat

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

func TestMessagesCombo_CommandcodeGoatRestoresToolResultAfterChatMember(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()

	goat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decode upstream request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/provider/v1/messages" {
			t.Errorf("upstream path = %q, want /provider/v1/messages", r.URL.Path)
		}
		found := false
		for i, msg := range body.Messages {
			if msg.Role != "user" && msg.Role != "assistant" {
				t.Errorf("upstream messages[%d].role = %q, want user or assistant", i, msg.Role)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if msg.Role != "user" {
				continue
			}
			blocks, _ := msg.Content.([]any)
			for _, raw := range blocks {
				block, _ := raw.(map[string]any)
				if block["type"] == "tool_result" && block["tool_use_id"] == "toolu_lookup" {
					found = true
				}
			}
		}
		if !found {
			t.Error("upstream did not receive the paired tool_result")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_test","type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":2}}`))
	}))
	defer goat.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear default test connections: %v", err)
	}
	seedConnDB(t, database, "deepseek", "conn-chat-first", "sk-test", first.URL+"/chat/completions")
	seedConnDB(t, database, "commandcode-goat", "conn-goat-second", "sk-test", goat.URL+"/provider/v1/chat/completions")
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('mixed-goat', 'mixed-goat', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		`["deepseek/deepseek-chat","cmc-goat/deepseek/deepseek-v4.1-flash"]`); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	h := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	h.HandleMessages(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{
		"model":"mixed-goat","max_tokens":128,
		"tools":[{"name":"lookup","input_schema":{"type":"object"}}],
		"messages":[
			{"role":"user","content":"Look up the status."},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_lookup","name":"lookup","input":{"item":"test"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_lookup","content":"ready"}]}
		]}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"message"`) {
		t.Fatalf("want Messages response, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

// A combo sanitizes the client's body once, for its first member. When that
// member is Anthropic the body still carries tool_use.caller and a system turn
// with output_config, which commandcode-goat rejects at messages.<n>.
func TestMessagesCombo_CommandcodeGoatDropsAnthropicOnlyFieldsAfterClaudeMember(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()
	goat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		for i, msg := range body.Messages {
			if msg.Role != "user" && msg.Role != "assistant" {
				t.Errorf("upstream messages[%d].role = %q, want user or assistant", i, msg.Role)
			}
		}
		if strings.Contains(string(raw), `"caller"`) {
			t.Error("upstream received tool_use.caller")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_test","type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":2}}`))
	}))
	defer goat.Close()
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear default test connections: %v", err)
	}
	seedConnDB(t, database, "claude", "conn-claude-first", "sk-ant-test", first.URL+"/v1/messages")
	seedConnDB(t, database, "commandcode-goat", "conn-goat-second", "sk-test", goat.URL+"/provider/v1/chat/completions")
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('claude-then-goat', 'claude-then-goat', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		`["cc/claude-sonnet-5-5","cmc-goat/deepseek/deepseek-v4.1-flash"]`); err != nil {
		t.Fatalf("seed combo: %v", err)
	}
	h := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	h.HandleMessages(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{
		"model":"claude-then-goat","max_tokens":128,"system":"sys",
		"tools":[{"name":"Bash","input_schema":{"type":"object"}}],
		"messages":[
			{"role":"user","content":"hi"},
			{"role":"system","content":[{"type":"text","text":"reminder"}],"output_config":{"effort":"high"}},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"Bash","input":{"c":"ls"},"caller":{"type":"direct"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"ok"}]}
		]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
