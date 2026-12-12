//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
)

// toolsPrefs renders the OpenRouter parameter-requirement object. A request
// that carries `tools` but is routed to a model that declares none gets a 400
// from upstream or a silently dropped field, so the steer exists to remove
// that member from the candidate set before dispatch.
func toolsPrefs() map[string]any {
	return map[string]any{"require_parameters": true}
}

// toolsBody is a chat request that sends a tool declaration, so the gateway's
// own detection reports a `tools` requirement.
func toolsBody(model string, prefs map[string]any) map[string]any {
	return map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": "Summarize the Go memory model."}},
		"tools": []map[string]any{{
			"type":     "function",
			"function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}},
		}},
		"stream":   false,
		"provider": prefs,
	}
}

// TestRequireParametersRemovesTheCombosUnsupportedMember pins the
// observable half: the gateway already demotes a member that lacks a required
// capability (ReorderByCapabilities), so ordering alone proves nothing. What
// this field adds is removal — an unsupporting member must not be reachable
// as a fallback once the supporting one fails.
func TestRequireParametersRemovesTheCombosUnsupportedMember(t *testing.T) {
	env := newEnv(t)

	supporting := env.NewUpstream(t, JSONResponder(http.StatusServiceUnavailable,
		`{"error":{"message":"supporting member down","type":"server_error"}}`))
	unsupporting := env.NewUpstream(t, chatCompletionResponder())

	// The supporting member leads the combo, so the ordering the gateway
	// already does cannot be what decides this test.
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", supporting, "sk-deepseek")
	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", unsupporting, "sk-openai")
	env.AddCombo(t, "combo-1", "resilient", []string{"deepseek/deepseek-chat", "openai/text-embedding-3-large"})

	// Control: unsteered, the leading member fails and the combo falls back
	// to the one that declares no tools. It is in the list and reachable.
	res := env.Post(t, "/v1/chat/completions", toolsBody("resilient", nil))
	if res.Status != http.StatusOK {
		t.Fatalf("unsteered request = %d, want 200 from the fallback member (body: %s)", res.Status, truncate(res.Body))
	}
	if got := unsupporting.Count(); got != 1 {
		t.Fatalf("unsteered fallback member received %d requests, want 1", got)
	}

	// Steered: the same member is removed rather than demoted, so the
	// request has nowhere to fall back to and fails instead of being served
	// by a model the client said could not answer it.
	res = env.Post(t, "/v1/chat/completions", toolsBody("resilient", toolsPrefs()))
	if res.Status == http.StatusOK {
		t.Fatalf("steered request was served (200) — the unsupporting member was demoted, not removed (body: %s)", truncate(res.Body))
	}
	if got := unsupporting.Count(); got != 1 {
		t.Errorf("unsupporting member received %d requests total, want 1 — the steer must remove it, not demote it", got)
	}
}

// TestRequireParametersRejectsAnUnsupportedSingleModel pins the single-model
// half: the request sent tools, its one model declares none, and that is a
// 400 naming what the model cannot serve — never a silent attempt that
// upstream rejects with something less legible.
func TestRequireParametersRejectsAnUnsupportedSingleModel(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", upstream, "sk-openai")

	res := env.Post(t, "/v1/chat/completions", toolsBody("openai/text-embedding-3-large", toolsPrefs()))
	if res.Status != http.StatusBadRequest {
		t.Fatalf("POST /v1/chat/completions = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
	}
	if msg := res.ErrorMessage(t); msg == "" {
		t.Error("error message is empty, want the missing-parameter reason")
	} else if !containsAll(msg, "tools") {
		t.Errorf("error message %q does not name the parameter the model lacks", msg)
	}
	if got := upstream.Count(); got != 0 {
		t.Errorf("unsupported upstream received %d requests, want 0", got)
	}
}

// TestRequireParametersAcceptsASupportingSingleModel is the control that keeps
// the test above honest: the same lane, the same requirement, a model that
// declares the parameter must be served normally.
func TestRequireParametersAcceptsASupportingSingleModel(t *testing.T) {
	env := newEnv(t)

	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", upstream, "sk-deepseek")

	res := env.Post(t, "/v1/chat/completions", toolsBody("deepseek/deepseek-chat", toolsPrefs()))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := upstream.Count(); got != 1 {
		t.Errorf("supporting upstream received %d requests, want 1", got)
	}
	if got := upstream.Last(t).Model(t); got != "deepseek-chat" {
		t.Errorf("serving model = %q, want deepseek-chat", got)
	}
}

// TestRequireParametersAbsentLeavesTheRequestAlone pins the inert case: the
// same request with no steer, and an unarmed `require_parameters: false`,
// both reach the member that lacks the parameter — exactly as they did
// before the field existed.
func TestRequireParametersAbsentLeavesTheRequestAlone(t *testing.T) {
	env := newEnv(t)

	withoutTools := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-groq", "groq", "Groq Account", withoutTools, "sk-groq")

	unsteered := toolsBody("groq/llama-3.3-70b-versatile", nil)
	res := env.Post(t, "/v1/chat/completions", unsteered)
	if res.Status != http.StatusOK {
		t.Fatalf("unsteered request = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := withoutTools.Count(); got != 1 {
		t.Errorf("unsteered upstream received %d requests, want 1", got)
	}

	// explicitly off: the field's documented default.
	res = env.Post(t, "/v1/chat/completions", toolsBody("groq/llama-3.3-70b-versatile",
		map[string]any{"require_parameters": false}))
	if res.Status != http.StatusOK {
		t.Fatalf("request with the requirement off = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := withoutTools.Count(); got != 2 {
		t.Errorf("upstream received %d requests, want 2 — an unarmed steer must not filter anything", got)
	}
}

// anthropicToolsBody is a Claude-Code-shaped /v1/messages request: the tool
// array carries the native Anthropic shape — a name and an input_schema,
// with neither a "type":"function" wrapper nor an OpenAI function member.
// The capability detector once skipped that shape entirely, so a steer sent
// on this surface filtered nothing.
func anthropicToolsBody(model string, prefs map[string]any) map[string]any {
	body := claudeMessagesBody(model, false)
	body["tools"] = []map[string]any{{
		"name":         "lookup",
		"description":  "Look up a doc",
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
	}}
	body["provider"] = prefs
	return body
}

// TestRequireParametersCoversNativeAnthropicTools pins the routed half of the
// detector fix: a /v1/messages client (Claude Code) sends tools in the native
// shape, and the steer must still remove a member that declares none. Before
// the detector learned that shape, this request passed every candidate and
// the advertised guarantee did not hold on the Anthropic surface.
func TestRequireParametersCoversNativeAnthropicTools(t *testing.T) {
	env := newEnv(t)

	unsupporting := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-openai", "openai", "OpenAI Account", unsupporting, "sk-openai")

	res := env.Post(t, "/v1/messages", anthropicToolsBody("openai/text-embedding-3-large", toolsPrefs()))
	if res.Status != http.StatusBadRequest {
		t.Fatalf("POST /v1/messages = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
	}
	if msg := res.ErrorMessage(t); msg == "" {
		t.Error("error message is empty, want the missing-parameter reason")
	} else if !containsAll(msg, "tools") {
		t.Errorf("error message %q does not name the parameter the model lacks", msg)
	}
	if got := unsupporting.Count(); got != 0 {
		t.Errorf("unsupporting upstream received %d requests, want 0 — the steer did not filter on the Anthropic surface", got)
	}

	// Control: the same lane with a model that declares tools is served.
	supporting := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Account", supporting, "sk-deepseek")
	res = env.Post(t, "/v1/messages", anthropicToolsBody("deepseek/deepseek-chat", toolsPrefs()))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/messages = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	if got := supporting.Count(); got != 1 {
		t.Errorf("supporting upstream received %d requests, want 1", got)
	}
}

// containsAll reports whether s carries every substring.
func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub != "" && !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
