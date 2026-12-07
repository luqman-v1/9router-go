//go:build integration

package integration

import (
	json "encoding/json/v2"
	"net/http"
	"testing"
)

// TestNousTinselAlphaRelaxesForcedToolChoice pins the reported 400
// ("This model supports only tool_choice \"auto\", \"required\" or \"none\""):
// nous/stealth/tinsel-alpha rejects a forced or hosted tool_choice pin, so
// the gateway must downgrade it to "auto" before dispatch. "required" is in
// the model's accepted set and must pass through untouched.
func TestNousTinselAlphaRelaxesForcedToolChoice(t *testing.T) {
	tests := []struct {
		name        string
		toolChoice  any
		wantForward any
	}{
		{name: "named pin becomes auto", toolChoice: map[string]any{"type": "function", "function": map[string]any{"name": "probe"}}, wantForward: "auto"},
		{name: "hosted web_search pin becomes auto", toolChoice: map[string]any{"type": "web_search"}, wantForward: "auto"},
		{name: "required passes through", toolChoice: "required", wantForward: "required"},
		{name: "auto passes through", toolChoice: "auto", wantForward: "auto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newEnv(t)
			upstream := env.NewUpstream(t, chatCompletionResponder())
			env.AddConnection(t, "conn-nous-tinsel", "nous", "Nous Tinsel", upstream, "sk-nous")

			body := map[string]any{
				"model":       "nous/stealth/tinsel-alpha",
				"messages":    []map[string]any{{"role": "user", "content": "hi"}},
				"tool_choice": tt.toolChoice,
				"tools": []map[string]any{{
					"type":     "function",
					"function": map[string]any{"name": "probe", "parameters": map[string]any{"type": "object"}},
				}},
			}

			res := env.Post(t, "/v1/chat/completions", body)
			if res.Status != http.StatusOK {
				t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
			}

			sent := upstream.Last(t)
			var forwarded map[string]any
			if err := json.Unmarshal(sent.Body, &forwarded); err != nil {
				t.Fatalf("decode forwarded body: %v", err)
			}
			if got := forwarded["tool_choice"]; got != tt.wantForward {
				t.Errorf("tool_choice on the wire = %#v, want %#v (body: %s)", got, tt.wantForward, sent.Body)
			}
		})
	}
}

// TestNousTinselAlphaComboRelaxesForcedToolChoice pins the same contract
// through the combo path, which is how the reported 400 reached the user:
// the request named a combo, and the combo's member was this nous model.
func TestNousTinselAlphaComboRelaxesForcedToolChoice(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-nous-tinsel", "nous", "Nous Tinsel", upstream, "sk-nous")
	env.AddCombo(t, "combo-nous-tinsel", "combo-wombo-nous", []string{"nous/stealth/tinsel-alpha"})

	body := map[string]any{
		"model":    "combo-wombo-nous",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
		"tools": []map[string]any{{
			"type":     "function",
			"function": map[string]any{"name": "probe", "parameters": map[string]any{"type": "object"}},
		}},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "probe"}},
	}

	res := env.Post(t, "/v1/chat/completions", body)
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions via combo = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := upstream.Last(t)
	var forwarded map[string]any
	if err := json.Unmarshal(sent.Body, &forwarded); err != nil {
		t.Fatalf("decode forwarded body: %v", err)
	}
	if got := forwarded["tool_choice"]; got != "auto" {
		t.Errorf("tool_choice on the wire through the combo = %#v, want auto (body: %s)", got, sent.Body)
	}
}
