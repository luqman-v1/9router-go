package executor

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// ChatGPT (plan) and WorkBuddy lane registration (upstream decolua/9router
// 91c02d64). Both lanes are new: the ChatGPT plan endpoint speaks Responses
// on api.openai.com, and WorkBuddy is Tencent's own OpenAI-compatible
// gateway. Neither has a generic stand-in in this registry.
func TestChatGptWorkBuddyLanesRegistered(t *testing.T) {
	for _, provider := range []string{"chatgpt", "workbuddy"} {
		if Get(provider) == nil {
			t.Errorf("no executor registered for %q (upstream 91c02d64)", provider)
		}
	}
}

// The plan scope gate: a token issued without chatgpt.tokens.use.direct must
// be refused with 403 and the upstream message, never forwarded.
func TestChatGptPlanScopeGate(t *testing.T) {
	tests := []struct {
		name     string
		connData map[string]any
		want     bool
	}{
		{"granted flag wins", map[string]any{"planScopeGranted": true}, true},
		{"granted scope list", map[string]any{"scopes": []any{"openid", "chatgpt.tokens.use.direct"}}, true},
		{"string slice scopes", map[string]any{"scopes": []string{"chatgpt.tokens.use.direct"}}, true},
		{"scope missing", map[string]any{"scopes": []any{"openid", "email"}}, false},
		{"no scopes at all fails closed", map[string]any{}, false},
		{"nil conn data fails closed", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := chatgptPlanScopeGranted(tt.connData); got != tt.want {
				t.Errorf("chatgptPlanScopeGranted = %v, want %v", got, tt.want)
			}
		})
	}
}

// The refusal itself reaches the client as an upstream error carrying 403,
// not a streamed 200.
func TestChatGptPlanScopeGateRefusal(t *testing.T) {
	rec := httptest.NewRecorder()
	req := &Request{Provider: "chatgpt", Body: []byte(`{"model":"gpt-6.2-sol","messages":[]}`)}
	err := ForwardChatGptPlan(rec, req)
	if err == nil {
		t.Fatal("ForwardChatGptPlan must refuse a token without the plan scope")
	}
	if !strings.Contains(err.Error(), "ChatGPT plan usage has not been authorized") {
		t.Errorf("unexpected refusal: %v", err)
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("refusal must carry 403: %v", err)
	}
}

// prepareChatGptBody: the unsupported params are stripped, a system role
// becomes developer, and client tools move into an additional_tools item.
func TestPrepareChatGptBody(t *testing.T) {
	in := []byte(`{
		"model":"gpt-6.2-sol",
		"stream":false,
		"temperature":0.7,
		"max_output_tokens":1024,
		"metadata":{"x":1},
		"_internal":"drop",
		"input":[
			{"type":"message","role":"system","content":[{"type":"input_text","text":"be nice"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}
		],
		"tools":[
			{"type":"function","name":"f","parameters":{"type":"object"}},
			{"type":"web_search"}
		]
	}`)
	out, err := prepareChatGptBody(in)
	if err != nil {
		t.Fatalf("prepareChatGptBody: %v", err)
	}
	got := string(out)
	for _, banned := range []string{`"temperature"`, `"max_output_tokens"`, `"metadata"`, `"_internal"`} {
		if strings.Contains(got, banned) {
			t.Errorf("body still carries %s: %s", banned, got)
		}
	}
	if strings.Contains(got, `"role":"system"`) {
		t.Errorf("system role must become developer: %s", got)
	}
	if !strings.Contains(got, `"role":"developer"`) {
		t.Errorf("developer role missing: %s", got)
	}
	if !strings.Contains(got, `"additional_tools"`) {
		t.Errorf("client tool must move to additional_tools: %s", got)
	}
	if !strings.Contains(got, `"web_search"`) {
		t.Errorf("hosted tool must stay declarative: %s", got)
	}
	if !strings.Contains(got, `"store":false`) || !strings.Contains(got, `"stream":true`) {
		t.Errorf("plan endpoint requires store=false and stream=true: %s", got)
	}
}

// An unsupported tool type is rejected, not forwarded.
func TestPrepareChatGptBodyRejectsUnsupportedTool(t *testing.T) {
	in := []byte(`{"model":"gpt-6.2-sol","input":[],"tools":[{"type":"code_interpreter"}]}`)
	if _, err := prepareChatGptBody(in); err == nil {
		t.Fatal("code_interpreter must be rejected for the plan endpoint")
	}
}

// WorkBuddy header derivation: the conversation and turn ids are stable
// across retries of the same unanswered turn.
func TestWorkBuddyAttributionHeadersStablePerTurn(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
		},
	}
	first := map[string]any{}
	withWorkbuddyHeaders(first, body)
	second := map[string]any{}
	withWorkbuddyHeaders(second, body)

	if first["X-Conversation-ID"] != second["X-Conversation-ID"] {
		t.Errorf("conversation id drifted: %v vs %v", first["X-Conversation-ID"], second["X-Conversation-ID"])
	}
	if first["X-Conversation-Request-ID"] != second["X-Conversation-Request-ID"] {
		t.Errorf("request id drifted for the same turn: %v vs %v", first["X-Conversation-Request-ID"], second["X-Conversation-Request-ID"])
	}
	if first["X-Request-ID"] != first["X-Conversation-Message-ID"] {
		t.Errorf("message id and request id must match: %v vs %v", first["X-Request-ID"], first["X-Conversation-Message-ID"])
	}
	if id, _ := first["X-Conversation-ID"].(string); len(id) != 32 {
		t.Errorf("conversation id = %q, want 32 hex chars", id)
	}
	// A different conversation gets a different id.
	other := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "other"}}}
	third := map[string]any{}
	withWorkbuddyHeaders(third, other)
	if third["X-Conversation-ID"] == first["X-Conversation-ID"] {
		t.Error("distinct conversations must not share an id")
	}
}

// WorkBuddy body repair: the competing-client strings are neutralized, the
// developer role is rewritten, and a missing system prompt is supplied.
func TestSanitizeWorkBuddyBody(t *testing.T) {
	body := map[string]any{
		"max_completion_tokens": 2048,
		"messages": []any{
			map[string]any{"role": "developer", "content": "You are Codex CLI"},
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	out := sanitizeWorkbuddyBody(body)
	if _, ok := out["max_completion_tokens"]; ok {
		t.Error("max_completion_tokens must be renamed")
	}
	switch got := out["max_tokens"].(type) {
	case int:
		if got != 2048 {
			t.Errorf("max_tokens = %d, want 2048", got)
		}
	case float64:
		if got != 2048 {
			t.Errorf("max_tokens = %v, want 2048", got)
		}
	default:
		t.Errorf("max_tokens = %v (%T), want 2048", out["max_tokens"], out["max_tokens"])
	}
	messages, _ := out["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2 (developer already became the system turn)", len(messages))
	}
	first, _ := messages[0].(map[string]any)
	if role, _ := first["role"].(string); role != "system" {
		t.Errorf("first role = %q, want system", role)
	}
	second, _ := messages[1].(map[string]any)
	if content, _ := second["content"].(string); strings.Contains(content, "Codex CLI") {
		t.Errorf("competing client string survived: %q", content)
	}

	// A history with no system turn at all gets the gateway's default one.
	bare := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	padded := sanitizeWorkbuddyBody(bare)
	bareMessages, _ := padded["messages"].([]any)
	if len(bareMessages) != 2 {
		t.Fatalf("messages = %d, want 2 (default system prepended)", len(bareMessages))
	}
	if role, _ := bareMessages[0].(map[string]any)["role"].(string); role != "system" {
		t.Errorf("first role = %q, want system", role)
	}
}

// WorkBuddy tool_choice: none drops the tool block; a named function
// collapses to its name; anything unrecognized is dropped.
func TestSanitizeWorkBuddyToolChoice(t *testing.T) {
	tests := []struct {
		name   string
		choice any
		want   any
	}{
		{"none drops everything", "none", nil},
		{"auto stays", "auto", "auto"},
		{"required stays", "required", "required"},
		{"function name", map[string]any{"type": "function", "function": map[string]any{"name": "f"}}, "f"},
		{"junk is dropped", map[string]any{"type": "magic"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := map[string]any{"tool_choice": tt.choice, "tools": []any{map[string]any{"type": "function"}}}
			sanitizeWorkbuddyToolChoice(body)
			if tt.want == nil {
				if _, ok := body["tool_choice"]; ok {
					t.Errorf("tool_choice must be gone: %v", body["tool_choice"])
				}
				if tt.choice == "none" {
					if _, ok := body["tools"]; ok {
						t.Error("tools must go with none")
					}
				}
				return
			}
			if body["tool_choice"] != tt.want {
				t.Errorf("tool_choice = %v, want %v", body["tool_choice"], tt.want)
			}
		})
	}
}

// WorkBuddy schema repair: tuple items collapse and a mixed-type enum splits.
// The two layers run the way the tool-parameter entry point runs them:
// structural first, vocabulary second.
func TestFitWorkBuddySchema(t *testing.T) {
	schema := map[string]any{
		"items": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "number"},
		},
	}
	if !fitWorkbuddySchema(schema, 0) {
		t.Fatal("fitWorkbuddySchema reported no change on a schema needing repair")
	}
	items, ok := schema["items"].(map[string]any)
	if !ok {
		t.Fatalf("items must become an object: %v", schema["items"])
	}
	if _, ok := items["anyOf"].([]any); !ok {
		t.Errorf("tuple items must become anyOf: %v", items)
	}

	// The vocabulary layer handles what the structural one does not: a
	// mixed-type enum splits into typed branches.
	vocab := map[string]any{
		"properties": map[string]any{
			"mode": map[string]any{"enum": []any{"a", 1, true, nil}},
		},
	}
	if !fitWorkbuddyShape(vocab, 0) {
		t.Fatal("fitWorkbuddyShape reported no change on a mixed enum")
	}
	props, _ := vocab["properties"].(map[string]any)
	mode, _ := props["mode"].(map[string]any)
	if _, ok := mode["anyOf"].([]any); !ok {
		t.Errorf("mixed enum must split into anyOf: %v", mode)
	}
	if _, ok := mode["enum"]; ok {
		t.Errorf("split enum must not keep a bare enum: %v", mode)
	}
}

// WorkBuddy history repair: adjacent assistants fold and a trailing
// commentary-only assistant turn is folded into its tool-carrying turn.
func TestRepairWorkBuddyHistoryMergesAdjacentAssistants(t *testing.T) {
	body := map[string]any{
		"tools": []any{map[string]any{"type": "function"}},
		"messages": []any{
			map[string]any{"role": "user", "content": "go"},
			map[string]any{"role": "assistant", "content": "thinking"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1"}}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
			map[string]any{"role": "assistant", "content": "done"},
		},
	}
	before := len(body["messages"].([]any))
	out := repairWorkbuddyHistory(body)
	messages, _ := out["messages"].([]any)
	if len(messages) >= before {
		t.Fatalf("history not repaired: %d messages remain of %d", len(messages), before)
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	if !workbuddyHasToolCalls(last) {
		t.Errorf("trailing commentary must fold into the tool-carrying turn: %v", last)
	}
	if content, _ := last["content"].(string); !strings.Contains(content, "done") {
		t.Errorf("folded commentary lost: %q", content)
	}
}
