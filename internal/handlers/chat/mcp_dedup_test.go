package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// mcpDedupRecorder captures the body the gateway dispatched upstream.
type mcpDedupRecorder struct {
	path string
	body []byte
}

func (r *mcpDedupRecorder) handler(w http.ResponseWriter, req *http.Request) {
	r.path = req.URL.Path
	r.body, _ = io.ReadAll(req.Body)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`))
}

func (r *mcpDedupRecorder) reset() { r.path, r.body = "", nil }

// withMCPDedupRegistryHost points the alitp-intl registry endpoints at rec's
// server, the shape a real Token Plan connection has (no baseUrl of its own).
func withMCPDedupRegistryHost(t *testing.T, rec *mcpDedupRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	original := providers.KnownProviders["alitp-intl"]
	t.Cleanup(func() { providers.KnownProviders["alitp-intl"] = original })
	patched := original
	patched.BaseURL = srv.URL + "/compatible-mode/v1/chat/completions"
	patched.ClaudeMessagesURL = srv.URL + "/apps/anthropic/v1/messages"
	providers.KnownProviders["alitp-intl"] = patched
	return srv
}

func seedMCPDedupConn(t *testing.T, h *ChatHandler) *ConnectionData {
	t.Helper()
	data := map[string]any{"apiKey": "sk-alitp"}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'alitp-intl', 'apikey', 'Alitp', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, "conn-mcpdedup", string(raw)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	_, connData, err := h.getBestConnection("alitp-intl", "conn-mcpdedup", nil, "claude-x")
	if err != nil {
		t.Fatalf("getBestConnection(alitp-intl): %v", err)
	}
	return connData
}

// TestMCPDedup_ClaudeStripsSupersededWebTools proves a /v1/messages caller
// (translator.ClientFormatClaude on the context) has the built-in web tools
// stripped when an Exa MCP tool is declared, while a /v1/chat/completions
// caller keeps them: the gate is the client wire format, not the body shape.
// A benign fake upstream captures the dispatched body; no live provider.
func TestMCPDedup_ClaudeStripsSupersededWebTools(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedMCPDedupConn(t, h)
	body := []byte(`{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"mcp__exa__web_search_exa","description":"exa","input_schema":{"type":"object"}},` +
		`{"name":"WebSearch","description":"builtin","input_schema":{"type":"object"}},` +
		`{"name":"Bash","description":"keep","input_schema":{"type":"object"}}]}`)

	// Claude lane: superseded built-ins are stripped, Exa and Bash survive.
	rec.reset()
	out := httptest.NewRecorder()
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: out, Provider: "alitp-intl", Model: "claude-x",
		ConnectionID: "conn-mcpdedup", ConnData: connData,
		Body: body, Endpoint: "/v1/v1/messages",
	}); err != nil {
		t.Fatalf("claude lane forward: %v — body: %s", err, out.Body.String())
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("claude lane body is not JSON: %v", err)
	}
	names := toolNames(t, sent["tools"])
	if contains(names, "WebSearch") {
		t.Errorf("claude lane kept superseded WebSearch: %v", names)
	}
	if !contains(names, "mcp__exa__web_search_exa") || !contains(names, "Bash") {
		t.Errorf("claude lane lost a tool it must keep: %v", names)
	}

	// Chat lane: same body, no Claude client format — nothing is stripped.
	rec.reset()
	out = httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: out, Provider: "alitp-intl", Model: "claude-x",
		ConnectionID: "conn-mcpdedup", ConnData: connData,
		Body: body, Endpoint: "/v1/chat/completions",
	}); err != nil {
		t.Fatalf("openai lane forward: %v — body: %s", err, out.Body.String())
	}
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("openai lane body is not JSON: %v", err)
	}
	names = toolNames(t, sent["tools"])
	if !contains(names, "WebSearch") {
		t.Errorf("openai lane lost WebSearch it must keep: %v", names)
	}
}

// TestMCPDedup_PreservesToolChoiceTarget proves a tool an explicit
// tool_choice forces is never stripped, even when a rule matches it: dropping
// it would leave the choice naming a tool no longer declared.
func TestMCPDedup_PreservesToolChoiceTarget(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	connData := seedMCPDedupConn(t, h)
	body := []byte(`{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
		`"tool_choice":{"type":"tool","name":"WebSearch"},` +
		`"tools":[{"name":"mcp__exa__web_search_exa","description":"exa","input_schema":{"type":"object"}},` +
		`{"name":"WebSearch","description":"builtin","input_schema":{"type":"object"}}]}`)

	rec.reset()
	out := httptest.NewRecorder()
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: out, Provider: "alitp-intl", Model: "claude-x",
		ConnectionID: "conn-mcpdedup", ConnData: connData,
		Body: body, Endpoint: "/v1/v1/messages",
	}); err != nil {
		t.Fatalf("claude lane forward: %v — body: %s", err, out.Body.String())
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("claude lane body is not JSON: %v", err)
	}
	names := toolNames(t, sent["tools"])
	if !contains(names, "WebSearch") {
		t.Errorf("forced tool_choice target was stripped: %v", names)
	}
}

func toolNames(t *testing.T, raw any) []string {
	t.Helper()
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("tools is not an array: %v", raw)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		if n, _ := m["name"].(string); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
