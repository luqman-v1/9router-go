package chat

import (
	"strings"
	"testing"

	"9router/proxy/internal/proxy/executor"
)

// joinDecoakEvents renders processed SSE events back to wire form.
func joinDecoakEvents(events []executor.SSEEvent) string {
	var b strings.Builder
	for _, ev := range events {
		if ev.Type != "" {
			b.WriteString("event: " + ev.Type + "\ndata: ")
		} else {
			b.WriteString("data: ")
		}
		b.Write(ev.Payload)
		b.WriteString("\n\n")
	}
	return b.String()
}

// Upstream 82d298f2 (decolua/9router): a client tool already named like a
// Claude Code native tool is forwarded unchanged, only the non-native tools
// get the _ide suffix, and the decoy that repeats a client-declared native
// name is dropped so tools[] carries no duplicate name.
func TestCloakClaudeTools_LoneNativeToolPlusCustomTool(t *testing.T) {
	req := map[string]any{
		"tools": []any{
			map[string]any{
				"name":         "Bash",
				"description":  "run shell",
				"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
			},
			map[string]any{"name": "todo_write", "input_schema": map[string]any{"type": "object"}},
		},
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{}},
			}},
		},
	}

	toolMap := cloakClaudeTools(req)

	names := map[string]int{}
	for _, raw := range req["tools"].([]any) {
		name, _ := raw.(map[string]any)["name"].(string)
		names[name]++
	}
	if names["Bash"] != 1 {
		t.Errorf("the client's Bash must appear once, unsuffixed: %v", names)
	}
	if names["Bash_ide"] != 0 {
		t.Errorf("the native name must not be suffixed: %v", names)
	}
	if names["todo_write_ide"] != 1 {
		t.Errorf("a non-native client tool must still be suffixed: %v", names)
	}
	for _, raw := range req["tools"].([]any) {
		tool, _ := raw.(map[string]any)
		if tool["name"] == "Bash" {
			if desc, _ := tool["description"].(string); desc != "run shell" {
				t.Errorf("the client's Bash description was replaced by a decoy: %q", desc)
			}
		}
	}
	if _, dup := toolMap["Bash_ide"]; dup {
		t.Errorf("Bash must not be recorded as renamed: %v", toolMap)
	}
	if got := toolMap["todo_write_ide"]; got != "todo_write" {
		t.Errorf("todo_write_ide must map back to todo_write, got %q", got)
	}
	blocks := req["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if got := blocks[0].(map[string]any)["name"]; got != "Bash" {
		t.Errorf("history tool_use named Bash must stay Bash, got %q", got)
	}
}

// The cloak forwards a client-declared native name verbatim, so the model may
// legitimately answer with a tool_use carrying that name. The decloaker must
// pass it through instead of reading it as an injected decoy and rewriting the
// call into "[Tool Bash is unavailable]" — that would drop a real tool call the
// client declares and can execute.
func TestCloakClaudeTools_NativeToolCallSurvivesDecloak(t *testing.T) {
	req := map[string]any{
		"tools": []any{
			map[string]any{"name": "Bash", "description": "run shell", "input_schema": map[string]any{"type": "object"}},
			map[string]any{"name": "ToolSearch", "input_schema": map[string]any{"type": "object"}},
		},
	}
	toolMap := cloakClaudeTools(req)
	if toolMap == nil {
		t.Fatal("the non-native client tool must still be cloaked")
	}

	call := []byte(`{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}`)
	out := executor.DecloakClaudeResponseBody(call, toolMap)
	if strings.Contains(string(out), "unavailable") || !strings.Contains(string(out), `"name":"Bash"`) ||
		!strings.Contains(string(out), `"type":"tool_use"`) {
		t.Errorf("a client-declared native tool call must survive decloaking, got %s", out)
	}

	start := `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"Bash","input":{}}}`
	events := executor.NewClaudeStreamDecloaker(toolMap).Events([]byte(start))
	streamed := joinDecoakEvents(events)
	if strings.Contains(streamed, "unavailable") || !strings.Contains(streamed, `"name":"Bash"`) {
		t.Errorf("a streamed native tool call must survive decloaking, got %s", streamed)
	}
}
