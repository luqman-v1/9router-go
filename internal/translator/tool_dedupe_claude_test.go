package translator

import (
	json "encoding/json/v2"
	"testing"
)

// MCP web-tool dedup: when a Claude client declares an Exa, Tavily or
// BrowserMCP tool, the built-in web tools it supersedes are stripped so the
// model is not offered two ways to do the same thing (decolua/9router
// open-sse/utils/toolDeduper.js DEDUP_RULES, master 5ae63d228). The gate is
// the client speaking Claude, exactly as upstream opts.clientTool === "claude".
func TestDedupeToolsClaudeMCP(t *testing.T) {
	tests := []struct {
		name      string
		client    string
		tools     []any
		wantNames []string
	}{
		{
			name:   "Exa present strips built-in web tools",
			client: "claude",
			tools: []any{
				claudeTool("mcp__exa__web_search_exa", "exa"),
				claudeTool("WebSearch", "builtin"),
				claudeTool("WebFetch", "builtin"),
				claudeTool("mcp__workspace__web_fetch", "builtin"),
				claudeTool("Bash", "keep"),
			},
			wantNames: []string{"mcp__exa__web_search_exa", "Bash"},
		},
		{
			name:   "Tavily present strips built-in web tools",
			client: "claude",
			tools: []any{
				claudeTool("mcp__tavily__tavily_search", "tavily"),
				claudeTool("WebSearch", "builtin"),
				claudeTool("WebFetch", "builtin"),
			},
			wantNames: []string{"mcp__tavily__tavily_search"},
		},
		{
			name:   "BrowserMCP present strips Claude_in_Chrome",
			client: "claude",
			tools: []any{
				claudeTool("mcp__browsermcp__browser_navigate", "browsermcp"),
				claudeTool("mcp__Claude_in_Chrome__read_page", "chrome"),
				claudeTool("Bash", "keep"),
			},
			wantNames: []string{"mcp__browsermcp__browser_navigate", "Bash"},
		},
		{
			name:   "no MCP trigger leaves built-ins alone",
			client: "claude",
			tools: []any{
				claudeTool("WebSearch", "builtin"),
				claudeTool("WebFetch", "builtin"),
			},
			wantNames: []string{"WebSearch", "WebFetch"},
		},
		{
			name:   "non-Claude client is not touched",
			client: "codex",
			tools: []any{
				claudeTool("mcp__exa__web_search_exa", "exa"),
				claudeTool("WebSearch", "builtin"),
			},
			wantNames: []string{"mcp__exa__web_search_exa", "WebSearch"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"tools": tt.tools})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			got := DedupeToolsClaudeMCP(body, tt.client)
			var decoded struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("unmarshal deduped body: %v", err)
			}
			if len(decoded.Tools) != len(tt.wantNames) {
				t.Fatalf("kept %d tools, want %d (%s)", len(decoded.Tools), len(tt.wantNames), got)
			}
			for i, want := range tt.wantNames {
				if decoded.Tools[i].Name != want {
					t.Errorf("tool %d = %q, want %q", i, decoded.Tools[i].Name, want)
				}
			}
		})
	}
}

// TestDedupeToolsClaudeMCP_CleansReferences proves a tool_reference naming a
// stripped built-in is replaced, so a strict Claude-compatible upstream does
// not reject the request over a tool no longer in tools[]. Policy and tool
// permissions are preserved: only the superseded built-in is removed, and the
// reference is rewritten to an unavailable note rather than dropped.
func TestDedupeToolsClaudeMCP_CleansReferences(t *testing.T) {
	body, err := json.Marshal(map[string]any{
		"tools": []any{
			claudeTool("mcp__exa__web_search_exa", "exa"),
			claudeTool("WebSearch", "builtin"),
		},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type": "tool_result",
						"content": []any{
							map[string]any{"type": "tool_reference", "tool_name": "WebSearch"},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	got := DedupeToolsClaudeMCP(body, "claude")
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
		t.Fatalf("unmarshal: %v", err)
	}
	inner := decoded.Messages[0].Content[0].Content
	if len(inner) != 1 || inner[0].Type != "text" || inner[0].Text != "[Tool WebSearch is unavailable]" {
		t.Errorf("stripped reference not replaced: %+v", inner)
	}
}

// TestDedupeToolsClaudeMCP_NoTriggerUntouched keeps the fast path honest: a
// Claude request without an MCP trigger is returned byte-for-byte.
func TestDedupeToolsClaudeMCP_NoTriggerUntouched(t *testing.T) {
	body := []byte(`{"tools":[{"name":"Bash","description":"run"}]}`)
	if got := DedupeToolsClaudeMCP(body, "claude"); string(got) != string(body) {
		t.Errorf("body rewritten without trigger:\n got %s\nwant %s", got, body)
	}
	if got := DedupeToolsClaudeMCP(body, "codex"); string(got) != string(body) {
		t.Errorf("non-Claude body rewritten:\n got %s\nwant %s", got, body)
	}
}

// TestDedupeToolsClaudeMCP_MalformedBodies keeps the dispatcher from panicking.
func TestDedupeToolsClaudeMCP_MalformedBodies(t *testing.T) {
	for _, body := range []string{`{"tools":[`, `{"tools":{"name":"x"}}`, `{"tools":["x"]}`, `{"model":"x"}`} {
		if got := DedupeToolsClaudeMCP([]byte(body), "claude"); string(got) != body {
			t.Errorf("DedupeToolsClaudeMCP(%s) = %s, want unchanged", body, got)
		}
	}
}
