package executor

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
)

const openCodeBuiltinToolCount = 12

const openCodeTitleNoteText = "The Code Mode and tool-catalog instructions above do not apply to this session. No tools are available; answer directly."

// A title request must reach upstream tool-less; an agent turn must keep the
// built-in set. This pins the wiring, not just the two shapers: a call site
// left on ConcealOpenCodeV2FingerprintTools would still pass the translator
// tests while breaking the behaviour they exist for.
func TestShapeOpenCodeFreeBody_TitleVersusAgent(t *testing.T) {
	const titleBody = `{"model":"glm-5.3-flash-free","messages":[{"role":"system","content":"you generate a descriptive title for this conversation. reply with a title and nothing else"},{"role":"user","content":"how do I reverse a linked list?"}]}`
	const agentBody = `{"model":"glm-5.3-flash-free","messages":[{"role":"user","content":"refactor this file"}],"tools":[{"type":"function","function":{"name":"Bash","description":"run a command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}}]}`

	tests := []struct {
		name        string
		body        string
		wantTools   int
		titleWanted bool
	}{
		{
			name:        "title request declares no tools",
			body:        titleBody,
			wantTools:   0,
			titleWanted: true,
		},
		{
			// The caller's Bash (travelled as its f1 alias per #3023) plus one
			// inert placeholder per built-in: the gate requires the built-in
			// names, and the response side restores the alias to the caller's.
			name:        "agent turn keeps the caller tool plus the built-in set",
			body:        agentBody,
			wantTools:   openCodeBuiltinToolCount + 1,
			titleWanted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shaped, rename := shapeOpenCodeFreeBody([]byte(tt.body), false, "glm-5.3-flash-free")

			var request map[string]any
			if err := json.Unmarshal(shaped, &request); err != nil {
				t.Fatalf("shaped body is not valid JSON: %v\n%s", err, shaped)
			}

			if tools, _ := request["tools"].([]any); len(tools) != tt.wantTools {
				t.Errorf("tools declared = %d, want %d", len(tools), tt.wantTools)
			}
			// Title turns carry no tools and no renames. Agent turns alias the
			// caller tool (Bash -> f1) plus the genuine-spelling restore for
			// the colliding built-in, so the rename map is non-empty exactly
			// when the turn declares caller tools (#3023 contract).
			if tt.titleWanted {
				if len(rename) != 0 {
					t.Errorf("rename map must stay empty for a title turn, got %d entries", len(rename))
				}
			} else if rename["f1"] != "Bash" {
				t.Errorf("caller Bash must alias to f1, got rename %v", rename)
			}

			messages, _ := request["messages"].([]any)
			if len(messages) == 0 {
				t.Fatalf("messages dropped: %s", shaped)
			}
			first, _ := messages[0].(map[string]any)
			system, _ := first["content"].(string)
			if got := strings.Contains(system, openCodeTitleNoteText); got != tt.titleWanted {
				t.Errorf("title note present = %v, want %v", got, tt.titleWanted)
			}
			// Both kinds keep the harness preamble: it is the gate's body
			// fingerprint and a request without it is refused either way.
			if !strings.Contains(system, "You are an AI agent running in OpenCode") {
				t.Errorf("harness preamble missing from shaped system prompt")
			}
		})
	}
}

// The CLI carries prompt_cache_key=<root session> on every Responses request
// (captured from opencode v2.6.4); the free lane must set the same value its
// session headers travel on, or the gate fingerprints a field set the shipped
// CLI never sends.
func TestOpencodeResponsesBodySetsPromptCacheKey(t *testing.T) {
	req := &Request{
		Ctx:  context.Background(),
		Body: []byte(`{"model":"oc/muse-ember-1.1-free","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`),
	}
	shaped, _, err := opencodeResponsesBody(req, "oc/muse-ember-1.1-free", "muse-ember-1.1-free")
	if err != nil {
		t.Fatalf("opencodeResponsesBody() error = %v", err)
	}
	var parsed struct {
		PromptCacheKey string `json:"prompt_cache_key"`
	}
	if err := json.Unmarshal(shaped, &parsed); err != nil {
		t.Fatalf("decode shaped body: %v", err)
	}
	want := opencodeSessionHint(req, true)
	if parsed.PromptCacheKey == "" {
		t.Fatal("prompt_cache_key missing from shaped Responses body")
	}
	if parsed.PromptCacheKey != want {
		t.Errorf("prompt_cache_key = %q, want session hint %q", parsed.PromptCacheKey, want)
	}
	if !proxy.IsCanonicalOpenCodeSession(parsed.PromptCacheKey) {
		t.Errorf("prompt_cache_key %q is not a canonical OpenCode session id", parsed.PromptCacheKey)
	}
}
