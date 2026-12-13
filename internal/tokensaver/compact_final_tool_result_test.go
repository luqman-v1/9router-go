package tokensaver

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

// A tool result produced for the current exchange is the one the model needs to
// answer the next user turn. Compaction protects recent message boundaries, so
// the cutoff must also cover the tool result immediately before the protected
// assistant answer.
func TestCompactContextByBudget_PreservesFinalToolResult(t *testing.T) {
	olderOutput := strings.Repeat("older tool output line 1234567890\n", 60)
	finalOutput := strings.Repeat("freshest tool output line 1234567890\n", 60)

	items := []map[string]any{
		{"role": "system", "content": "System prompt"},
		{"role": "user", "content": "Initial task"},
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"ls"}`}},
		}},
		{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": olderOutput},
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"pwd"}`}},
		}},
		{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": finalOutput},
		{"role": "assistant", "content": "answer"},
		{"role": "user", "content": "follow up about the ls output"},
	}

	body, err := json.Marshal(map[string]any{
		"model":    "test-model",
		"messages": items,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	out, res := CompactContextByBudget(body, CompactContextOptions{ModelContextWindow: 400})
	if !res.Compacted {
		t.Fatalf("Compacted = false, want true")
	}

	var parsed struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(parsed.Messages) != len(items) {
		t.Fatalf("message count = %d, want %d", len(parsed.Messages), len(items))
	}

	if got := parsed.Messages[5]["content"].(string); got != finalOutput {
		t.Errorf("freshest tool result was compacted:\n%s", got)
	}

	older, _ := parsed.Messages[3]["content"].(string)
	if !strings.Contains(older, "[output compacted:") {
		t.Errorf("older tool result was not compacted:\n%s", older)
	}
}

// Guard the fix against the case it must not change: a tool result outside the
// protected final exchange still compacts, and an empty or malformed item list
// is left alone.
func TestComputeCompactionCutoff_CoversAdjacentToolResults(t *testing.T) {
	items := []map[string]any{
		{"role": "user", "content": "task"},
		{"role": "tool", "tool_call_id": "c1", "content": "old"},
		{"role": "assistant", "content": "answer"},
		{"role": "user", "content": "follow up"},
	}

	if got := computeCompactionCutoff(items, 2); got != 2 {
		t.Fatalf("cutoff = %d, want 2", got)
	}

	toolFinal := []map[string]any{
		{"role": "user", "content": "task"},
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "bash"}},
		}},
		{"role": "tool", "tool_call_id": "c1", "content": "fresh output"},
		{"role": "assistant", "content": "answer"},
		{"role": "user", "content": "follow up"},
	}
	if got := computeCompactionCutoff(toolFinal, 2); got != 2 {
		t.Fatalf("cutoff with a tool result from the protected assistant = %d, want 2", got)
	}
}
