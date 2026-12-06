package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samber/lo"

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
	if lo.Contains(names, "WebSearch") {
		t.Errorf("claude lane kept superseded WebSearch: %v", names)
	}
	if !lo.Contains(names, "mcp__exa__web_search_exa") || !lo.Contains(names, "Bash") {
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
	if !lo.Contains(names, "WebSearch") {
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
	if !lo.Contains(names, "WebSearch") {
		t.Errorf("forced tool_choice target was stripped: %v", names)
	}
}

// TestMCPDedup_OpenAIShapedFixtures covers both OpenAI tool encodings while
// preserving the Claude-client gate and forced-choice behavior. The upstream
// is a local synthetic recorder, never a provider.
func TestMCPDedup_OpenAIShapedFixtures(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantNames []string
	}{
		{
			name: "nested OpenAI tools strip superseded web tool",
			body: `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
				`"tools":[{"type":"function","function":{"name":"mcp__exa__web_search_exa","description":"exa","parameters":{"type":"object"}}},` +
				`{"type":"function","function":{"name":"WebSearch","description":"builtin","parameters":{"type":"object"}}},` +
				`{"type":"function","function":{"name":"Bash","description":"keep","parameters":{"type":"object"}}}]}`,
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name: "nested OpenAI forced choice survives",
			body: `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
				`"tool_choice":{"type":"function","function":{"name":"WebSearch"}},` +
				`"tools":[{"type":"function","function":{"name":"mcp__exa__web_search_exa","description":"exa","parameters":{"type":"object"}}},` +
				`{"type":"function","function":{"name":"WebSearch","description":"builtin","parameters":{"type":"object"}}}]}`,
			wantNames: []string{"mcp__exa__web_search_exa", "WebSearch"},
		},
		{
			name: "flat OpenAI tools strip superseded web tool",
			body: `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
				`"tools":[{"type":"function","name":"mcp__exa__web_search_exa","description":"exa","parameters":{"type":"object"}},` +
				`{"type":"function","name":"WebSearch","description":"builtin","parameters":{"type":"object"}},` +
				`{"type":"function","name":"Bash","description":"keep","parameters":{"type":"object"}}]}`,
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name: "flat OpenAI forced choice survives",
			body: `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
				`"tool_choice":{"type":"function","name":"WebSearch"},` +
				`"tools":[{"type":"function","name":"mcp__exa__web_search_exa","description":"exa","parameters":{"type":"object"}},` +
				`{"type":"function","name":"WebSearch","description":"builtin","parameters":{"type":"object"}}]}`,
			wantNames: []string{"mcp__exa__web_search_exa", "WebSearch"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &mcpDedupRecorder{}
			srv := withMCPDedupRegistryHost(t, rec)
			defer srv.Close()

			h, cleanup := setupHandlerForForward(t)
			defer cleanup()
			connData := seedMCPDedupConn(t, h)

			out := httptest.NewRecorder()
			ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
			if err := h.tryForwardWithConnection(forwardRequestParams{
				Ctx: ctx, W: out, Provider: "alitp-intl", Model: "claude-x",
				ConnectionID: "conn-mcpdedup", ConnData: connData,
				Body: []byte(tt.body), Endpoint: "/v1/v1/messages",
			}); err != nil {
				t.Fatalf("forward: %v — body: %s", err, out.Body.String())
			}
			var sent map[string]any
			if err := json.Unmarshal(rec.body, &sent); err != nil {
				t.Fatalf("upstream body is not JSON: %v", err)
			}
			got := toolNames(t, sent["tools"])
			if len(got) != len(tt.wantNames) {
				t.Fatalf("kept tools = %v, want %v", got, tt.wantNames)
			}
			for _, want := range tt.wantNames {
				if !lo.Contains(got, want) {
					t.Errorf("kept tools = %v, missing %q", got, want)
				}
			}
		})
	}
}

// TestMCPDedup_OAuthCloakDoesNotBypassRules proves the dedup gate runs before
// the OAuth cloaking block suffixes client tool names with "_ide". An inert
// sk-ant-oat token on an Anthropic-shaped upstream takes the cloaking path; the
// MCP trigger and the superseded built-in must still be matched by their
// original declared names, not by a suffixed form. A benign fake upstream
// captures the dispatched body; no live provider.
func TestMCPDedup_OAuthCloakDoesNotBypassRules(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()

	// sk-ant-oat token forces the OAuth cloaking branch (isOAuth || token
	// substring) on the Anthropic-shaped registry host.
	data := map[string]any{"apiKey": "sk-ant-oat-test"}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'alitp-intl', 'apikey', 'AlitpOauth', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, "conn-mcpdedup-oauth", string(raw)); err != nil {
		t.Fatalf("seed oauth connection: %v", err)
	}
	_, connData, err := h.getBestConnection("alitp-intl", "conn-mcpdedup-oauth", nil, "claude-x")
	if err != nil {
		t.Fatalf("getBestConnection(oauth): %v", err)
	}

	body := []byte(`{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"mcp__exa__web_search_exa","description":"exa","input_schema":{"type":"object"}},` +
		`{"name":"WebSearch","description":"builtin","input_schema":{"type":"object"}},` +
		`{"name":"Bash","description":"keep","input_schema":{"type":"object"}}]}`)

	rec.reset()
	out := httptest.NewRecorder()
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: out, Provider: "alitp-intl", Model: "claude-x",
		ConnectionID: "conn-mcpdedup-oauth", ConnData: connData,
		Body: body, Endpoint: "/v1/v1/messages",
	}); err != nil {
		t.Fatalf("oauth lane forward: %v — body: %s", err, out.Body.String())
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("oauth lane body is not JSON: %v", err)
	}
	names := toolNames(t, sent["tools"])
	// The client's superseded built-in must be gone. A bare "WebSearch" here
	// is the cloaker's own decoy (CCDecoyTools), not the client tool; the
	// bypass signal is the suffixed form the cloaker would have produced from
	// the client's declaration had dedup run too late.
	if lo.Contains(names, "WebSearch_ide") {
		t.Errorf("oauth lane kept superseded WebSearch_ide (dedup bypassed by cloak): %v", names)
	}
	if !lo.Contains(names, "mcp__exa__web_search_exa") && !lo.Contains(names, "mcp__exa__web_search_exa_ide") {
		t.Errorf("oauth lane lost the MCP trigger: %v", names)
	}
	if !lo.Contains(names, "Bash") && !lo.Contains(names, "Bash_ide") {
		t.Errorf("oauth lane lost a tool it must keep: %v", names)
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
			continue
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if n, _ := fn["name"].(string); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}
