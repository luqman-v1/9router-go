//go:build integration

package integration

import (
	json "encoding/json/v2"
	"net/http"
	"testing"

	"9router/proxy/internal/providers"
)

// TestDeclaredForcedToolChoiceRelaxesPins pins the capability-driven path on
// the real router: a temporary model whose caps declare
// forcedToolChoice:false receives "auto" for named/hosted pins, while the
// accepted "required"/"auto" strings pass through. No provider or model
// name participates in the decision.
func TestDeclaredForcedToolChoiceRelaxesPins(t *testing.T) {
	tests := []struct {
		name        string
		toolChoice  any
		wantForward any
	}{
		{name: "named pin becomes auto", toolChoice: map[string]any{"type": "function", "function": map[string]any{"name": "probe"}}, wantForward: "auto"},
		{name: "hosted pin becomes auto", toolChoice: map[string]any{"type": "web_search"}, wantForward: "auto"},
		{name: "required passes through", toolChoice: "required", wantForward: "required"},
		{name: "auto passes through", toolChoice: "auto", wantForward: "auto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newEnv(t)
			upstream := env.NewUpstream(t, chatCompletionResponder())
			env.AddConnection(t, "conn-temporary", "nous", "Temporary", upstream, "sk-nous")
			providers.SetCustomModelCaps("nous", "temporary-model", providers.Capabilities{
				ForcedToolChoice: new(false),
			})
			t.Cleanup(func() {
				providers.ClearCustomModelCaps()
			})

			body := map[string]any{
				"model":       "nous/temporary-model",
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

// TestRejectedToolChoiceRetriesWithoutDeclaration pins the reactive safety
// net: an undeclared temporary model can answer the exact unsupported-pin
// refusal once, and the generic OpenAI executor replays that turn with the
// pin downgraded instead of failing the combo attempt.
func TestRejectedToolChoiceRetriesWithoutDeclaration(t *testing.T) {
	env := newEnv(t)
	calls := 0
	upstream := env.NewUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"unsupported_tool_choice","message":"This model supports only tool_choice \"auto\", \"required\" or \"none\""}}`))
			return
		}
		chatCompletionResponder()(w, r)
	})
	env.AddConnection(t, "conn-temporary-reactive", "nous", "Temporary Reactive", upstream, "sk-nous")
	env.AddCombo(t, "combo-temporary-reactive", "temporary-combo", []string{"nous/temporary-model"})

	body := map[string]any{
		"model":    "temporary-combo",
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
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want one refusal plus one rewritten replay", calls)
	}
	sent := upstream.Last(t)
	var forwarded map[string]any
	if err := json.Unmarshal(sent.Body, &forwarded); err != nil {
		t.Fatalf("decode forwarded body: %v", err)
	}
	if got := forwarded["tool_choice"]; got != "auto" {
		t.Errorf("tool_choice on the replay = %#v, want auto (body: %s)", got, sent.Body)
	}
}
