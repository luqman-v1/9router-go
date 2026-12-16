package tokensaver

import (
	json "encoding/json/v2"
	"slices"
	"testing"
)

// pairLane flattens a message lane into ordered "role:text" entries, so an
// injection-order assertion never depends on JSON key order.
func pairLane(t *testing.T, body []byte, key string) []string {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("unmarshal %s: %v", body, err)
	}
	arr, _ := req[key].([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		out = append(out, role+":"+pairTurnText(m))
	}
	return out
}

func TestInjectPromptPairs(t *testing.T) {
	pairs := []PromptPair{{User: "EX USER", Assistant: "EX ASSISTANT"}}
	tests := []struct {
		name         string
		body         string
		claudeNative bool
		lane         string
		want         []string
	}{
		{
			name:         "claude prepends pairs before the original messages",
			body:         `{"system":"base","messages":[{"role":"user","content":"hi"}]}`,
			claudeNative: true,
			lane:         "messages",
			want:         []string{"user:EX USER", "assistant:EX ASSISTANT", "user:hi"},
		},
		{
			name: "chat prepends pairs after the leading system turn",
			body: `{"messages":[{"role":"system","content":"base"},{"role":"user","content":"hi"}]}`,
			lane: "messages",
			want: []string{"system:base", "user:EX USER", "assistant:EX ASSISTANT", "user:hi"},
		},
		{
			name: "chat prepends pairs when the body has no system turn",
			body: `{"messages":[{"role":"user","content":"hi"}]}`,
			lane: "messages",
			want: []string{"user:EX USER", "assistant:EX ASSISTANT", "user:hi"},
		},
		{
			name: "responses prepends pair items before the original input",
			body: `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			lane: "input",
			want: []string{"user:EX USER", "assistant:EX ASSISTANT", "user:hi"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, did := InjectPromptPairs([]byte(tt.body), pairs, tt.claudeNative)
			if !did {
				t.Fatalf("InjectPromptPairs() did = false, want true")
			}
			if lane := pairLane(t, got, tt.lane); !slices.Equal(lane, tt.want) {
				t.Errorf("lane = %v, want %v\ngot body: %s", lane, tt.want, got)
			}
		})
	}
}

func TestInjectPromptPairsNoOps(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		noPair bool // zero-value pairs: nothing to prepend
	}{
		{name: "empty pair list", body: `{"messages":[{"role":"user","content":"hi"}]}`, noPair: true},
		{name: "continued responses session", body: `{"previous_response_id":"r","messages":[{"role":"user","content":"hi"}]}`},
		{name: "continued conversation", body: `{"conversation":"c","messages":[{"role":"user","content":"hi"}]}`},
		{name: "no message lane", body: `{"model":"gpt"}`},
		{name: "tool result leads the lane", body: `{"messages":[{"role":"tool","content":"out"},{"role":"user","content":"hi"}]}`},
		{name: "claude tool result leads the lane", body: `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"out"}]},{"role":"user","content":"hi"}]}`},
		{name: "responses tool output leads the lane", body: `{"input":[{"type":"function_call_output","call_id":"c","output":"out"}]}`},
		{name: "not json", body: `not json`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			var pairs []PromptPair
			if !tt.noPair {
				pairs = []PromptPair{{User: "EX USER", Assistant: "EX ASSISTANT"}}
			}
			got, did := InjectPromptPairs(body, pairs, false)
			if did {
				t.Fatalf("did = true, want false; got %s", got)
			}
			if string(got) != string(body) {
				t.Fatalf("body changed:\ngot:  %s\nwant: %s", got, body)
			}
		})
	}
}

// TestInjectPromptPairsIdempotent pins the shared-history contract: the
// original messages are reused by fallback attempts, so a second pass over
// a body that already carries the pairs must add nothing.
func TestInjectPromptPairsIdempotent(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	pairs := []PromptPair{{User: "EX USER", Assistant: "EX ASSISTANT"}}
	first, did := InjectPromptPairs(body, pairs, false)
	if !did {
		t.Fatal("first injection did = false, want true")
	}
	second, did := InjectPromptPairs(first, pairs, false)
	if did {
		t.Fatalf("second injection did = true, want false; got %s", second)
	}
	if string(second) != string(first) {
		t.Fatalf("second pass changed the body:\ngot:  %s\nwant: %s", second, first)
	}
}
