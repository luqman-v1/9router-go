package translator

import (
	json "encoding/json/v2"
	"testing"
)

// MCP web-tool dedup: when the caller speaks Claude and declares an Exa,
// Tavily or BrowserMCP tool, the built-in web tools it supersedes are stripped
// so the model is not offered two ways to do the same thing (decolua/9router
// open-sse/utils/toolDeduper.js DEDUP_RULES, master 5ae63d228). The caller in
// fallback_forward.go gates this on the client wire format, exactly as upstream
// runs the rules for opts.clientTool === "claude" only; the gate itself is
// pinned by the handler tests in internal/handlers/chat/mcp_dedup_test.go.
func TestDedupeToolsClaudeMCP(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantNames []string
	}{
		{
			name:      "Exa present strips built-in web tools",
			body:      toolBody(`"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearch"},{"name":"WebFetch"},{"name":"mcp__workspace__web_fetch"},{"name":"Bash"}]`),
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name:      "Exa web fetch trigger strips built-in web tools",
			body:      toolBody(`"tools":[{"name":"mcp__exa__web_fetch_exa"},{"name":"WebSearch"},{"name":"WebFetch"}]`),
			wantNames: []string{"mcp__exa__web_fetch_exa"},
		},
		{
			name:      "Tavily present strips built-in web tools",
			body:      toolBody(`"tools":[{"name":"mcp__tavily__tavily_extract"},{"name":"WebSearch"},{"name":"WebFetch"}]`),
			wantNames: []string{"mcp__tavily__tavily_extract"},
		},
		{
			name:      "BrowserMCP strips the Claude_in_Chrome prefix family",
			body:      toolBody(`"tools":[{"name":"mcp__browsermcp__browser_navigate"},{"name":"mcp__Claude_in_Chrome__read_page"},{"name":"Bash"}]`),
			wantNames: []string{"mcp__browsermcp__browser_navigate", "Bash"},
		},
		{
			name:      "no MCP trigger leaves built-ins alone",
			body:      toolBody(`"tools":[{"name":"WebSearch"},{"name":"WebFetch"}]`),
			wantNames: []string{"WebSearch", "WebFetch"},
		},
		{
			name:      "an unrelated mcp prefix does not trigger",
			body:      toolBody(`"tools":[{"name":"mcp__exa__other_tool"},{"name":"WebSearch"}]`),
			wantNames: []string{"mcp__exa__other_tool", "WebSearch"},
		},
		{
			name:      "exact-name strip does not reach a longer name",
			body:      toolBody(`"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearchCustom"}]`),
			wantNames: []string{"mcp__exa__web_search_exa", "WebSearchCustom"},
		},
		{
			// A Claude client can ride an OpenAI-shaped body by the time a
			// later combo member is tried, so both wire shapes must match.
			name:      "nested OpenAI function tools strip built-ins",
			body:      toolBody(`"tools":[{"type":"function","function":{"name":"mcp__tavily__tavily_search"}},{"type":"function","function":{"name":"WebSearch"}},{"type":"function","function":{"name":"Bash"}}]`),
			wantNames: []string{"mcp__tavily__tavily_search", "Bash"},
		},
		{
			name:      "flat OpenAI function tools strip built-ins",
			body:      toolBody(`"tools":[{"type":"function","name":"mcp__exa__web_search_exa"},{"type":"function","name":"WebSearch"},{"type":"function","name":"Bash"}]`),
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name:      "forced tool_choice target is never stripped",
			body:      toolBody(`"tool_choice":{"type":"tool","name":"WebSearch"},` + `"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearch"},{"name":"WebFetch"}]`),
			wantNames: []string{"mcp__exa__web_search_exa", "WebSearch"},
		},
		{
			name:      "forced nested OpenAI tool_choice target is never stripped",
			body:      toolBody(`"tool_choice":{"type":"function","function":{"name":"WebFetch"}},` + `"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearch"},{"name":"WebFetch"}]`),
			wantNames: []string{"mcp__exa__web_search_exa", "WebFetch"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DedupeToolsClaudeMCP([]byte(tt.body))
			var decoded struct {
				Tools []struct {
					Name string `json:"name"`
					Fn   struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("unmarshal deduped body: %v — %s", err, got)
			}
			if len(decoded.Tools) != len(tt.wantNames) {
				t.Fatalf("kept %d tools, want %d — %s", len(decoded.Tools), len(tt.wantNames), got)
			}
			for i, want := range tt.wantNames {
				gotName := decoded.Tools[i].Name
				if gotName == "" {
					gotName = decoded.Tools[i].Fn.Name
				}
				if gotName != want {
					t.Errorf("tool %d = %q, want %q — %s", i, gotName, want, got)
				}
			}
		})
	}
}

// toolBody wraps a tools clause in a minimal Claude Messages request.
func toolBody(toolsClause string) string {
	return `{"model":"claude-x","max_tokens":16,` + toolsClause + `,"messages":[{"role":"user","content":"hi"}]}`
}

// TestDedupeToolsClaudeMCP_NoTriggerUntouched keeps the fast path honest: a
// request without an MCP trigger is returned byte-for-byte, so the prompt
// cache keys and the hot path do not pay for a re-marshal.
func TestDedupeToolsClaudeMCP_NoTriggerUntouched(t *testing.T) {
	body := toolBody(`"tools":[{"name":"WebSearch"},{"name":"WebFetch"}]`)
	if got := DedupeToolsClaudeMCP([]byte(body)); string(got) != body {
		t.Errorf("body rewritten without trigger:\n got %s\nwant %s", got, body)
	}
}

// TestDedupeToolsClaudeMCP_MalformedBodies keeps the dispatcher from panicking:
// any body the decoder cannot read as a tools array is passed through.
func TestDedupeToolsClaudeMCP_MalformedBodies(t *testing.T) {
	for _, body := range []string{
		`{"tools":[`,
		`{"tools":{"name":"x"}}`,
		`{"tools":["x"]}`,
		`{"model":"x"}`,
	} {
		if got := DedupeToolsClaudeMCP([]byte(body)); string(got) != body {
			t.Errorf("DedupeToolsClaudeMCP(%s) = %s, want unchanged", body, got)
		}
	}
}

// TestDedupeToolsClaudeMCP_CleansReferences proves a tool_reference naming a
// stripped built-in is replaced, so a strict Claude-compatible upstream does
// not reject the request over a tool no longer in tools[]. Policy and tool
// permissions are preserved: only the superseded built-in is removed, and the
// reference is rewritten to an unavailable note rather than dropped.
func TestDedupeToolsClaudeMCP_CleansReferences(t *testing.T) {
	body := `{"model":"claude-x","max_tokens":16,` +
		`"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearch"}],` +
		`"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[` +
		`{"type":"tool_reference","tool_name":"WebSearch"},{"type":"text","text":"kept"}]}]}]}`
	got := DedupeToolsClaudeMCP([]byte(body))
	var decoded struct {
		Messages []struct {
			Content []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("unmarshal: %v — %s", err, got)
	}
	inner := decoded.Messages[0].Content[0].Content
	if len(inner) != 1 || inner[0].Type != "text" || inner[0].Text != "kept" {
		t.Errorf("stripped reference not removed: %+v — %s", inner, got)
	}
}

// TestDedupeToolsClaudeMCP_ReplacesEmptiedResult proves a tool_result left
// with no content gets the placeholder note instead of an empty array, which
// is itself invalid on the Claude wire.
func TestDedupeToolsClaudeMCP_ReplacesEmptiedResult(t *testing.T) {
	body := `{"model":"claude-x","max_tokens":16,` +
		`"tools":[{"name":"mcp__exa__web_search_exa"},{"name":"WebSearch"}],` +
		`"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[` +
		`{"type":"tool_reference","tool_name":"WebSearch"}]}]}]}`
	got := DedupeToolsClaudeMCP([]byte(body))
	var decoded struct {
		Messages []struct {
			Content []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("unmarshal: %v — %s", err, got)
	}
	inner := decoded.Messages[0].Content[0].Content
	if len(inner) != 1 || inner[0].Type != "text" ||
		inner[0].Text != "[Tool WebSearch is unavailable]" {
		t.Errorf("emptied result not noted: %+v — %s", inner, got)
	}
}
