package translator

import (
	json "9router/proxy/internal/fastjson"
	"strings"
	"testing"
)

// The mid-history role:"system" turn may stay only when the body is shaped
// for the mid-conversation-system beta (upstream shouldUseMidConversationSystem,
// decolua/9router 85e9243f).
func TestShouldUseMidConversationSystem(t *testing.T) {
	shaped := []byte(`{"model":"claude-opus-5-5","system":"be brief","tools":[{"name":"Bash","input_schema":{}}],
		"messages":[{"role":"user","content":"hi"},{"role":"system","content":"reminder"}]}`)
	var req map[string]any
	if err := json.Unmarshal(shaped, &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !shouldUseMidConversationSystem(req, "claude-opus-5-5") {
		t.Error("a capable model with tools and a user turn before the system turn must keep it")
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"no top-level system", `{"model":"claude-opus-5-5","tools":[{"name":"Bash"}],"messages":[{"role":"user","content":"hi"},{"role":"system","content":"r"}]}`},
		{"no tools", `{"model":"claude-opus-5-5","system":"be brief","messages":[{"role":"user","content":"hi"},{"role":"system","content":"r"}]}`},
		{"no user turn before the system turn", `{"model":"claude-opus-5-5","system":"be brief","tools":[{"name":"Bash"}],"messages":[{"role":"system","content":"r"},{"role":"user","content":"hi"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(tc.body), &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if shouldUseMidConversationSystem(m, "claude-opus-5-5") {
				t.Error("must fold when the shape is not beta-eligible")
			}
		})
	}

	t.Run("an uncapable model folds", func(t *testing.T) {
		var m map[string]any
		if err := json.Unmarshal([]byte(`{"model":"claude-3-5-haiku","system":"s","tools":[{"name":"Bash"}],"messages":[{"role":"user","content":"hi"},{"role":"system","content":"r"}]}`), &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if shouldUseMidConversationSystem(m, "claude-3-5-haiku") {
			t.Error("haiku 3.5 must fold")
		}
	})
}

func TestSanitizeClaudePassthroughForKeepsMidConversationSystemOnClaude(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":"be brief","tools":[{"name":"Bash","input_schema":{}}],
		"messages":[{"role":"user","content":"hi"},{"role":"system","content":"reminder"}]}`)

	kept := SanitizeClaudePassthroughFor(body, false, "claude", "claude-opus-5-5")
	if !strings.Contains(string(kept), `"role":"system"`) || !strings.Contains(string(kept), "reminder") {
		t.Errorf("mid-history system turn folded on the claude provider:\n%s", kept)
	}

	// Any other provider still folds: the beta belongs to Anthropic's own lane.
	folded := SanitizeClaudePassthroughFor(body, false, "minimax-code", "claude-opus-5-5")
	if strings.Contains(string(folded), `"role":"system"`) {
		t.Errorf("system turn survived on a non-claude provider:\n%s", folded)
	}
}
