//go:build integration

package integration

import (
	"net/http"
	"testing"
)

// comboCustomOrderEnv seeds a fallback combo whose first seat is a custom
// provider node's model and whose second seat is a registry vision model.
// The capacity-adapter pools are disabled so no default pool model can dial
// a real endpoint and mask the ordering under test.
func comboCustomOrderEnv(t *testing.T, customResponder func(w http.ResponseWriter, r *http.Request)) (env *Env, customUp, builtinUp *Upstream) {
	t.Helper()
	env = newEnv(t)
	if err := env.Repo.UpdateSettingsRaw(map[string]any{
		"capacityAdapter": map[string]any{
			"vision":     map[string]any{"enabled": false},
			"pdf":        map[string]any{"enabled": false},
			"audioInput": map[string]any{"enabled": false},
			"videoInput": map[string]any{"enabled": false},
		},
	}); err != nil {
		t.Fatalf("disable capacity adapter: %v", err)
	}

	customUp = env.NewUpstream(t, customResponder)
	builtinUp = env.NewUpstream(t, chatCompletionResponder())

	const nodeID = "openai-compatible-chat-bn"
	env.AddConnection(t, "conn-bn", nodeID, "BN Node", customUp, "sk-bn")
	if _, err := env.Repo.CreateProviderNode(nodeID, "openai-compatible", "BN Node",
		`{"prefix":"bn","apiType":"openai-compatible"}`); err != nil {
		t.Fatalf("create provider node: %v", err)
	}
	env.AddConnection(t, "conn-openai", "openai", "Vision Account", builtinUp, "sk-oai")
	env.AddCombo(t, "combo-custom-first", "custom-first",
		[]string{"bn/deepseek-v4-flash", "openai/gpt-4o"})
	return env, customUp, builtinUp
}

func comboImageToolsBody(model string) map[string]any {
	return map[string]any{
		"model":  model,
		"stream": false,
		"tools": []map[string]any{{
			"type":     "function",
			"function": map[string]any{"name": "get_weather", "parameters": map[string]any{"type": "object"}},
		}},
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "what is in this picture?"},
				{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
			},
		}},
	}
}

// The reported bug: with strategy fallback and the custom seat first, an
// image+tools request was served by the registry vision seat behind it —
// the custom upstream was never dialed — because the capability reorder
// tiered the custom seat 2 (no table declares vision for its bare model
// id) against the registry seat's declared vision. Fallback order is the
// operator's contract: the first seat is tried first, and only its own
// failure advances the chain.
func TestComboFallbackCustomSeatFirstServesImageRequest(t *testing.T) {
	env, customUp, builtinUp := comboCustomOrderEnv(t, chatCompletionResponder())

	res := env.Post(t, "/v1/chat/completions", comboImageToolsBody("custom-first"))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := customUp.Count(); got != 1 {
		t.Errorf("custom upstream received %d requests, want 1 (it is the combo's first seat)", got)
	}
	if got := builtinUp.Count(); got != 0 {
		t.Errorf("registry vision upstream received %d requests, want 0 while the first seat serves", got)
	}
}

// The other half of the contract: the reorder never drops a seat. When the
// custom upstream fails, the chain still advances to the registry seat.
func TestComboFallbackCustomSeatFailureAdvancesToRegistrySeat(t *testing.T) {
	env, customUp, builtinUp := comboCustomOrderEnv(t,
		JSONResponder(http.StatusInternalServerError, `{"error":{"message":"boom","type":"server_error"}}`))

	res := env.Post(t, "/v1/chat/completions", comboImageToolsBody("custom-first"))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 from the fallback seat (body: %s)", res.Status, truncate(res.Body))
	}
	if got := customUp.Count(); got != 1 {
		t.Errorf("custom upstream received %d requests, want 1 attempted first seat", got)
	}
	if got := builtinUp.Count(); got != 1 {
		t.Errorf("registry upstream received %d requests, want 1 fallback attempt", got)
	}
}
