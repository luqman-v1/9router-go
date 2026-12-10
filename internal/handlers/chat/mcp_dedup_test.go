package chat

import (
	"context"
	json "encoding/json/v2"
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
	w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen4-max",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`))
}

func (r *mcpDedupRecorder) reset() { r.path, r.body = "", nil }

// withMCPDedupRegistryHost points the alitp-intl registry endpoints at rec's
// server, the shape a real Token Plan connection has (no baseUrl of its own),
// so both lanes under test resolve from the registry.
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

// seedMCPDedupConn seeds one alitp-intl connection carrying apiKey and hands
// back its resolved connection data for tryForwardWithConnection.
func seedMCPDedupConn(t *testing.T, h *ChatHandler, id, apiKey string) *ConnectionData {
	t.Helper()
	data := map[string]any{"apiKey": apiKey}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	q := `INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'alitp-intl', 'apikey', 'Alitp', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`
	if _, err := h.Repo.RawDB().Exec(q, id, string(raw)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	_, connData, err := h.getBestConnection("alitp-intl", id, nil, mcpDedupModel)
	if err != nil {
		t.Fatalf("getBestConnection(alitp-intl): %v", err)
	}
	return connData
}

const mcpDedupModel = "qwen4-max"

// mcpDedupBody is one client request carrying both an MCP web tool and the
// built-ins it supersedes: the duplicate capability strict Claude-compatible
// upstreams reject.
func mcpDedupBody(extra string) []byte {
	return []byte(`{"model":"` + mcpDedupModel + `","max_tokens":16,` +
		`"messages":[{"role":"user","content":"hi"}],` + extra +
		`"tools":[{"name":"mcp__exa__web_search_exa","description":"exa","input_schema":{"type":"object"}},` +
		`{"name":"WebSearch","description":"builtin","input_schema":{"type":"object"}},` +
		`{"name":"Bash","description":"keep","input_schema":{"type":"object"}}]}`)
}

// mcpToolNames reads the declared tool names out of a dispatched body, in
// either wire shape (Claude flat name, OpenAI function wrapper).
func mcpToolNames(t *testing.T, raw any) []string {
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

// mcpSentNames forwards body through tryForwardWithConnection and returns the
// tool names the fake upstream actually received.
func mcpSentNames(t *testing.T, rec *mcpDedupRecorder, h *ChatHandler, connData *ConnectionData, ctx context.Context, endpoint string, body []byte) []string {
	t.Helper()
	rec.reset()
	out := httptest.NewRecorder()
	if err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: ctx, W: out, Provider: "alitp-intl", Model: mcpDedupModel,
		ConnectionID: "conn-mcpdedup", ConnData: connData,
		Body: body, Endpoint: endpoint,
	}); err != nil {
		t.Fatalf("%s forward: %v — body: %s", endpoint, err, out.Body.String())
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("%s upstream body is not JSON: %v — %s", endpoint, err, rec.body)
	}
	return mcpToolNames(t, sent["tools"])
}

// TestMCPDedup_GatesOnClientWireFormat proves the gate is the endpoint the
// caller used, not the body shape: the same /v1/messages request loses the
// superseded built-ins on the Claude lane, while an identical body arriving as
// a Chat Completions caller keeps them. A benign fake upstream captures the
// dispatched bodies; no live provider is contacted.
func TestMCPDedup_GatesOnClientWireFormat(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	connData := seedMCPDedupConn(t, h, "conn-mcpdedup", "sk-alitp")
	body := mcpDedupBody("")

	claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	names := mcpSentNames(t, rec, h, connData, claudeCtx, "/v1/v1/messages", body)
	if lo.Contains(names, "WebSearch") || lo.Contains(names, "WebFetch") {
		t.Error("claude lane kept a superseded built-in web tool", string(rec.body))
	}
	if !lo.Contains(names, "mcp__exa__web_search_exa") || !lo.Contains(names, "Bash") {
		t.Error("claude lane lost a tool it must keep", string(rec.body))
	}
	if rec.path != "/apps/anthropic/v1/messages" {
		t.Errorf("claude lane dialled %q, want /apps/anthropic/v1/messages", rec.path)
	}

	names = mcpSentNames(t, rec, h, connData, context.Background(), "/v1/chat/completions", body)
	if !lo.Contains(names, "WebSearch") || !lo.Contains(names, "Bash") {
		t.Error("chat lane lost a tool no rule touches", string(rec.body))
	}
}

// TestMCPDedup_ClaudeClientWithoutTrigger is the control: a Claude client that
// declares only the built-ins has no trigger, so nothing is stripped.
func TestMCPDedup_ClaudeClientWithoutTrigger(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	connData := seedMCPDedupConn(t, h, "conn-mcpdedup-builtin", "sk-alitp")
	body := []byte(`{"model":"` + mcpDedupModel + `","max_tokens":16,` +
		`"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"WebSearch","description":"builtin","input_schema":{"type":"object"}},` +
		`{"name":"WebFetch","description":"builtin","input_schema":{"type":"object"}}]}`)

	claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	names := mcpSentNames(t, rec, h, connData, claudeCtx, "/v1/v1/messages", body)
	if !lo.Contains(names, "WebSearch") || !lo.Contains(names, "WebFetch") {
		t.Errorf("claude lane without a trigger lost the built-ins: %v — %s", names, rec.body)
	}
}

// TestMCPDedup_PreservesToolChoiceTarget proves a tool an explicit tool_choice
// forces is never stripped: dropping it would leave the choice naming a tool
// no longer declared, which strict upstreams reject.
func TestMCPDedup_PreservesToolChoiceTarget(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	connData := seedMCPDedupConn(t, h, "conn-mcpdedup-choice", "sk-alitp")
	body := mcpDedupBody(`"tool_choice":{"type":"tool","name":"WebSearch"},`)

	claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	names := mcpSentNames(t, rec, h, connData, claudeCtx, "/v1/v1/messages", body)
	if !lo.Contains(names, "WebSearch") {
		t.Errorf("forced tool_choice target was stripped: %v — %s", names, rec.body)
	}
}

// TestMCPDedup_OpenAIShapedBody covers the case a combo leaves behind: the
// /v1/messages caller still speaks Claude, but the body was converted for an
// OpenAI-shaped member, so the tools arrive as function wrappers. Both OpenAI
// encodings are deduped, and a forced choice survives either.
func TestMCPDedup_OpenAIShapedBody(t *testing.T) {
	tests := []struct {
		name      string
		extra     string
		tools     string
		wantNames []string
	}{
		{
			name:      "nested function tools strip superseded web tool",
			extra:     "",
			tools:     `"tools":[{"type":"function","function":{"name":"mcp__exa__web_search_exa","parameters":{"type":"object"}}},{"type":"function","function":{"name":"WebSearch","parameters":{"type":"object"}}},{"type":"function","function":{"name":"Bash","parameters":{"type":"object"}}}]`,
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name:      "flat function tools strip superseded web tool",
			extra:     "",
			tools:     `"tools":[{"type":"function","name":"mcp__exa__web_search_exa","parameters":{"type":"object"}},{"type":"function","name":"WebSearch","parameters":{"type":"object"}},{"type":"function","name":"Bash","parameters":{"type":"object"}}]`,
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name:      "nested forced choice survives",
			extra:     `"tool_choice":{"type":"function","function":{"name":"WebSearch"}},`,
			tools:     `"tools":[{"type":"function","function":{"name":"mcp__exa__web_search_exa","parameters":{"type":"object"}}},{"type":"function","function":{"name":"WebSearch","parameters":{"type":"object"}}}]`,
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
			connData := seedMCPDedupConn(t, h, "conn-mcpdedup-openai", "sk-alitp")
			body := []byte(`{"model":"` + mcpDedupModel + `","max_tokens":16,` +
				`"messages":[{"role":"user","content":"hi"}],` + tt.extra + tt.tools + `}`)

			claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
			got := mcpSentNames(t, rec, h, connData, claudeCtx, "/v1/v1/messages", body)
			if len(got) != len(tt.wantNames) {
				t.Fatalf("kept tools = %v, want %v — %s", got, tt.wantNames, rec.body)
			}
			for _, want := range tt.wantNames {
				if !lo.Contains(got, want) {
					t.Errorf("kept tools = %v, missing %q — %s", got, want, rec.body)
				}
			}
		})
	}
}

// TestMCPDedup_RunsBeforeOAuthCloaking proves the ordering that matters: the
// OAuth cloaking block suffixes client tool names with "_ide", so a dedup that
// ran after it would never match the exact rule names. The token is an inert
// shape only; a benign fake upstream captures the dispatched body.
func TestMCPDedup_RunsBeforeOAuthCloaking(t *testing.T) {
	rec := &mcpDedupRecorder{}
	srv := withMCPDedupRegistryHost(t, rec)
	defer srv.Close()

	h, cleanup := setupHandlerForForward(t)
	defer cleanup()
	// Assembled from pieces so no contiguous credential shape lands in the file.
	oauthToken := "sk-ant-" + "oat01-inert-probe-token"
	connData := seedMCPDedupConn(t, h, "conn-mcpdedup-oauth", oauthToken)

	claudeCtx := translator.WithClientFormat(context.Background(), translator.ClientFormatClaude)
	names := mcpSentNames(t, rec, h, connData, claudeCtx, "/v1/v1/messages", mcpDedupBody(""))
	// The suffixed form is what the cloaker produces from the client's
	// declaration: its presence means the rules ran too late to match.
	if lo.Contains(names, "WebSearch_ide") {
		t.Errorf("dedup ran after the cloak, so the superseded tool survived as WebSearch_ide: %v", names)
	}
	if !lo.Contains(names, "mcp__exa__web_search_exa_ide") && !lo.Contains(names, "mcp__exa__web_search_exa") {
		t.Errorf("MCP trigger lost on the OAuth lane: %v", names)
	}
	if !lo.Contains(names, "Bash_ide") && !lo.Contains(names, "Bash") {
		t.Errorf("OAuth lane lost a tool it must keep: %v", names)
	}
}
