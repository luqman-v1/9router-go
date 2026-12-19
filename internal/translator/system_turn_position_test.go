package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return req
}

func rolesOf(req map[string]any) []string {
	msgs, _ := req["messages"].([]any)
	roles := make([]string, 0, len(msgs))
	for _, mRaw := range msgs {
		msg, _ := mRaw.(map[string]any)
		role, _ := msg["role"].(string)
		roles = append(roles, role)
	}
	return roles
}

// A reminder injected mid-history is refused by the API, and because the turn
// stays in history every later turn fails too. Its text moves into the adjacent
// user turn — not the system field, which would bust the prompt cache for the
// whole history every time a new reminder appears.
func TestSanitizeClaudePassthrough_LiftsMidArraySystemTurn(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"system":"base rules","messages":[
		{"role":"user","content":"one"},
		{"role":"assistant","content":"two"},
		{"role":"system","content":"The user has not heard from you in a while."},
		{"role":"user","content":"three"}
	]}`)

	out := SanitizeClaudePassthrough(body, false)
	req := decodeBody(t, out)

	if got := rolesOf(req); len(got) != 3 || got[0] != "user" || got[1] != "assistant" || got[2] != "user" {
		t.Fatalf("system turn should be gone, roles = %v", got)
	}
	if system, _ := req["system"].(string); system != "base rules" {
		t.Errorf("system field must stay byte-stable for the cache, got %q", system)
	}
	msgs, _ := req["messages"].([]any)
	last, _ := msgs[2].(map[string]any)
	blocks, _ := last["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("user turn should carry its text plus the reminder, got %#v", last["content"])
	}
	first, _ := blocks[0].(map[string]any)
	second, _ := blocks[1].(map[string]any)
	if first["text"] != "three" || !strings.Contains(second["text"].(string), "has not heard from you") {
		t.Errorf("unexpected blocks %#v", blocks)
	}
}

// A reminder right after a user turn joins that turn, after its tool_result
// blocks, so the earlier history and the system field stay untouched.
func TestSanitizeClaudePassthrough_LiftsSystemTurnIntoPreviousUser(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"system":"base","messages":[
		{"role":"user","content":"one"},
		{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]},
		{"role":"system","content":"reminder"}
	]}`)
	req := decodeBody(t, SanitizeClaudePassthrough(body, false))
	if system, _ := req["system"].(string); system != "base" {
		t.Errorf("system = %q", system)
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("roles = %v", rolesOf(req))
	}
	blocks, _ := msgs[2].(map[string]any)["content"].([]any)
	if len(blocks) != 2 || blocks[0].(map[string]any)["type"] != "tool_result" {
		t.Fatalf("tool_result must stay first, got %#v", blocks)
	}
	if !strings.Contains(blocks[1].(map[string]any)["text"].(string), "reminder") {
		t.Errorf("reminder missing: %#v", blocks[1])
	}
}

// With no user turn on either side, the text falls back to the system field;
// a block-array system field gains a text block rather than being replaced.
func TestSanitizeClaudePassthrough_LiftsSystemBlocks(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,
		"system":[{"type":"text","text":"base"}],
		"messages":[
			{"role":"user","content":"one"},
			{"role":"assistant","content":"two"},
			{"role":"system","content":[{"type":"text","text":"late reminder"}]},
			{"role":"assistant","content":"three"}
		]}`)

	req := decodeBody(t, SanitizeClaudePassthrough(body, false))
	blocks, ok := req["system"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("system should hold both blocks, got %#v", req["system"])
	}
	last, _ := blocks[1].(map[string]any)
	if text, _ := last["text"].(string); text != "late reminder" {
		t.Errorf("lifted text = %q", text)
	}
}

// A user turn whose content is a bare block object keeps that text; only the
// reminder is appended. Losing it would silently drop user content.
func TestSanitizeClaudePassthrough_KeepsBareObjectContentWhenLifting(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[
		{"role":"user","content":{"type":"text","text":"ORIGINAL"}},
		{"role":"system","content":"REMINDER"}
	]}`)
	req := decodeBody(t, SanitizeClaudePassthrough(body, false))
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("roles = %v", rolesOf(req))
	}
	blocks, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("want original + reminder, got %#v", blocks)
	}
	if blocks[0].(map[string]any)["text"] != "ORIGINAL" {
		t.Errorf("user text lost: %#v", blocks)
	}
	if !strings.Contains(blocks[1].(map[string]any)["text"].(string), "REMINDER") {
		t.Errorf("reminder missing: %#v", blocks[1])
	}
}

// Clean history stays byte-identical; the pass only fires when it has work.
func TestSanitizeClaudePassthrough_SystemAtHeadUntouched(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[{"role":"system","content":"rules"},{"role":"user","content":"hi"}]}`)
	if out := SanitizeClaudePassthrough(body, false); string(out) != string(body) {
		t.Fatalf("body should be untouched, got %s", out)
	}
}

// output_config is legal only on the directive-only turn. On a turn that does
// carry content the API answers "messages.<n>.output_config: Extra inputs are
// not permitted" and refuses the whole request, so the key is stripped there.
func TestSanitizeClaudePassthrough_StripsOutputConfigFromContentTurn(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[
		{"role":"user","content":"one","output_config":{"format":"text"}},
		{"role":"assistant","content":"two"}
	]}`)

	req := decodeBody(t, SanitizeClaudePassthrough(body, false))
	msgs, _ := req["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	if _, ok := first["output_config"]; ok {
		t.Error("output_config on a content turn must be stripped")
	}
	if first["content"] != "one" {
		t.Errorf("content must survive, got %#v", first["content"])
	}
}

// Claude Code sends a system turn that carries text AND output_config. Only
// Anthropic accepts a system role mid-history, so every other lane must fold it
// into a user turn; the directive exemption belongs to Anthropic alone.
func TestSanitizeClaudePassthroughFor_FoldsDirectiveSystemTurnForForeignLane(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[
		{"role":"user","content":"hi"},
		{"role":"system","content":[{"type":"text","text":"reminder"}],"output_config":{"effort":"high"}},
		{"role":"assistant","content":"ok"},
		{"role":"user","content":"next"}
	]}`)
	for _, provider := range []string{"commandcode-goat", "minimax-code"} {
		out := SanitizeClaudePassthroughFor(body, false, provider, "m")
		if strings.Contains(string(out), `"role":"system"`) {
			t.Errorf("%s: system turn survived:\n%s", provider, out)
		}
		if !strings.Contains(string(out), "reminder") {
			t.Errorf("%s: reminder text lost:\n%s", provider, out)
		}
	}
	if out := SanitizeClaudePassthroughFor(body, false, "claude", "m"); !strings.Contains(string(out), `"role":"system"`) {
		t.Errorf("claude: directive turn must stay:\n%s", out)
	}
}

// caller is Anthropic's agent attribution; another lane's validator rejects it
// on tool_use too ("Invalid input at messages.<n>.content").
func TestSanitizeClaudePassthroughFor_DropsToolUseCallerForForeignLane(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"Bash","input":{"c":"ls"},"caller":{"type":"direct"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"ok"}]}
	]}`)
	if out := SanitizeClaudePassthroughFor(body, false, "commandcode-goat", "m"); strings.Contains(string(out), `"caller"`) {
		t.Errorf("caller reached a foreign lane:\n%s", out)
	}
	if out := SanitizeClaudePassthroughFor(body, false, "claude", "m"); !strings.Contains(string(out), `"caller"`) {
		t.Errorf("caller must stay on claude:\n%s", out)
	}
}

// Claude Code's ToolSearch answers with tool_reference blocks inside the
// tool_result; commandcode-goat rejects them ("Invalid input at
// messages.<n>.content"), so a foreign lane gets text naming the tool instead.
func TestSanitizeClaudePassthroughFor_FlattensToolReferenceForForeignLane(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":16,"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"ToolSearch","input":{"q":"web"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":[{"type":"tool_reference","tool_name":"WebSearch"}]}]}
	]}`)
	out := string(SanitizeClaudePassthroughFor(body, false, "commandcode-goat", "m"))
	if strings.Contains(out, `"tool_reference"`) || !strings.Contains(out, "WebSearch") {
		t.Errorf("tool_reference must become text on a foreign lane:\n%s", out)
	}
	if out := SanitizeClaudePassthroughFor(body, false, "claude", "m"); !strings.Contains(string(out), `"tool_reference"`) {
		t.Errorf("tool_reference must stay on claude:\n%s", out)
	}
}
